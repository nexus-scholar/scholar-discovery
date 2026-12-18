package crossref

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func queryFixture() discovery.Query {
	from, to := 2015, 2024
	return discovery.Query{
		Concepts: []discovery.Concept{
			{Terms: []string{"weed segmentation", "weed mapping"}, Operator: "OR"},
			{Terms: []string{"uav"}, Operator: "AND"},
		},
		FromYear: &from, ToYear: &to, Languages: []string{"en"}, OpenAccess: true,
	}
}

const worksFixture = `{
  "status": "ok",
  "message-type": "work-list",
  "message": {
    "total-results": 120,
    "next-cursor": "next-page",
    "items": [
      {
        "DOI": "10.1000/ABC",
        "title": ["Weed mapping with drones"],
        "author": [
          {"given": "Ada", "family": "Rossi"},
          {"family": "Chen"}
        ],
        "issued": {"date-parts": [[2022, 5, 1]]},
        "abstract": "<jats:p>Weed &amp; crop mapping from <jats:italic>UAV</jats:italic> imagery.</jats:p>",
        "container-title": ["Precision Agriculture"],
        "type": "journal-article",
        "URL": "https://example.org/paper"
      },
      {
        "DOI": "10.1000/def",
        "title": [],
        "author": [],
        "issued": {"date-parts": []},
        "abstract": "",
        "container-title": [],
        "type": "posted-content"
      }
    ]
  }
}`

func TestTranslateDisclosesUnexpressedConstraints(t *testing.T) {
	provider := New(Config{Enabled: true, Mailto: func() string { return "lab@example.org" }})
	translated, err := provider.Translate(queryFixture())
	if err != nil {
		t.Fatal(err)
	}
	if translated.Query != "weed segmentation weed mapping uav" {
		t.Fatalf("executed text = %q", translated.Query)
	}
	for _, missing := range []string{"boolean_operators", "languages", "open_access"} {
		if !contains(translated.Unapplied, missing) {
			t.Fatalf("unapplied %q missing from %+v", missing, translated.Unapplied)
		}
	}
	if len(translated.Notes) == 0 {
		t.Fatal("expected translation notes")
	}
	params := map[string]string{}
	for _, param := range translated.Params {
		params[param.Name] = param.Value
	}
	if params["filter"] != "from-pub-date:2015-01-01,until-pub-date:2024-12-31" {
		t.Fatalf("filter = %q", params["filter"])
	}
	if _, stored := params["mailto"]; stored {
		t.Fatal("the contact email must not be part of the persisted translation")
	}
}

func TestFetchSendsContactAtTransportTime(t *testing.T) {
	var seen url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query()
		_, _ = w.Write([]byte(`{"message":{"total-results":0,"items":[]}}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, Mailto: func() string { return "lab@example.org" }, BaseURL: server.URL})
	translated, _ := provider.Translate(discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"uav"}}}})
	if _, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 10); err != nil {
		t.Fatal(err)
	}
	if seen.Get("mailto") != "lab@example.org" {
		t.Fatalf("contact email not sent at transport time: %v", seen)
	}
}

func TestFetchNormalizesRecordsAndPaging(t *testing.T) {
	var seen url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/works" {
			t.Errorf("path = %q", r.URL.Path)
		}
		seen = r.URL.Query()
		_, _ = w.Write([]byte(worksFixture))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	translated, _ := provider.Translate(queryFixture())
	batch, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Get("query") != "weed segmentation weed mapping uav" || seen.Get("rows") != "2" || seen.Get("cursor") != "*" {
		t.Fatalf("unexpected request params: %v", seen)
	}
	if !strings.Contains(seen.Get("select"), "DOI") {
		t.Fatalf("select projection missing: %q", seen.Get("select"))
	}
	if batch.Total == nil || *batch.Total != 120 || !batch.HasMore || batch.Next.Token != "next-page" {
		t.Fatalf("unexpected envelope: %+v", batch)
	}
	first := batch.Records[0]
	if first.Provider != Key || first.ProviderID != "10.1000/abc" || first.DOI != "10.1000/abc" ||
		first.Title != "Weed mapping with drones" || first.Abstract != "Weed & crop mapping from UAV imagery." ||
		first.Venue != "Precision Agriculture" || first.Year == nil || *first.Year != 2022 ||
		len(first.Authors) != 2 || first.Authors[0] != "Ada Rossi" || first.Authors[1] != "Chen" {
		t.Fatalf("unexpected record: %+v", first)
	}
	if batch.Records[1].ProviderID == "" || batch.Records[1].Year != nil {
		t.Fatalf("fallback identity missing: %+v", batch.Records[1])
	}
}

func TestFetchStopsPagingOnAShortPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"total-results":0,"next-cursor":"still-set","items":[{"DOI":"10.1/one","title":["Only"]}]}}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	translated, _ := provider.Translate(discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"uav"}}}})
	batch, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if batch.HasMore {
		t.Fatalf("a short page must end paging: %+v", batch)
	}
}

// Crossref's Aug 2026 cursor rules require every follow-up request to
// resend all original parameters and use that page's next-cursor.
func TestFetchCursorPagesResendAllOriginalParams(t *testing.T) {
	page := func(nextCursor string, dois ...string) string {
		items := make([]string, len(dois))
		for i, doi := range dois {
			items[i] = fmt.Sprintf(`{"DOI":%q,"title":["Paper"]}`, doi)
		}
		return fmt.Sprintf(`{"message":{"total-results":5,"next-cursor":%q,"items":[%s]}}`, nextCursor, strings.Join(items, ","))
	}
	var requests []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		requests = append(requests, query)
		switch query.Get("cursor") {
		case "*":
			_, _ = w.Write([]byte(page("page-2-token", "10.1/one", "10.1/two")))
		case "page-2-token":
			_, _ = w.Write([]byte(page("page-3-token", "10.1/three", "10.1/four")))
		case "page-3-token":
			// A short final page ends paging despite a next-cursor.
			_, _ = w.Write([]byte(page("page-4-token", "10.1/five")))
		default:
			t.Errorf("unexpected cursor %q", query.Get("cursor"))
			_, _ = w.Write([]byte(page("")))
		}
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, Mailto: func() string { return "lab@example.org" }, BaseURL: server.URL})
	translated, err := provider.Translate(queryFixture())
	if err != nil {
		t.Fatal(err)
	}
	cursor := discovery.Cursor{}
	records := 0
	for i := 0; i < 10; i++ {
		batch, err := provider.Fetch(context.Background(), translated, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		records += len(batch.Records)
		if !batch.HasMore {
			break
		}
		cursor = batch.Next
		if i == 9 {
			t.Fatal("cursor walk did not terminate")
		}
	}
	if records != 5 {
		t.Fatalf("records = %d, want 5 across three pages", records)
	}
	wantCursors := []string{"*", "page-2-token", "page-3-token"}
	if len(requests) != len(wantCursors) {
		t.Fatalf("requests = %d, want %d cursor pages: %v", len(requests), len(wantCursors), requests)
	}
	for i, seen := range requests {
		if seen.Get("cursor") != wantCursors[i] {
			t.Fatalf("request %d cursor = %q, want per-page %q", i, seen.Get("cursor"), wantCursors[i])
		}
		if seen.Get("query") != "weed segmentation weed mapping uav" ||
			seen.Get("filter") != "from-pub-date:2015-01-01,until-pub-date:2024-12-31" ||
			seen.Get("rows") != "2" ||
			seen.Get("select") != "DOI,title,author,issued,abstract,container-title,type,URL" ||
			seen.Get("mailto") != "lab@example.org" {
			t.Fatalf("request %d did not repeat all original params: %v", i, seen)
		}
		if seen.Get("sort") != "" {
			t.Fatalf("request %d sent sort %q, which Crossref rejects with cursors", i, seen.Get("sort"))
		}
	}
}

func TestFetchMapsFailuresAndMalformedEnvelopes(t *testing.T) {
	statusServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	provider := New(Config{Enabled: true, BaseURL: statusServer.URL})
	_, err := provider.Fetch(context.Background(), discovery.TranslatedQuery{Provider: Key}, discovery.Cursor{}, 10)
	var failure *discovery.ProviderError
	if !errors.As(err, &failure) || failure.Code != discovery.CodeAuth {
		t.Fatalf("auth failure mapped to %+v", err)
	}
	statusServer.Close()

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"message":{}}`))
	}))
	defer broken.Close()
	provider = New(Config{Enabled: true, BaseURL: broken.URL})
	if _, err := provider.Fetch(context.Background(), discovery.TranslatedQuery{Provider: Key}, discovery.Cursor{}, 10); !errors.As(err, &failure) || failure.Code != discovery.CodeInvalidResponse {
		t.Fatalf("malformed envelope mapped to %+v", err)
	}
}

func TestResolveByDOI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/works/10.1000/abc" {
			t.Errorf("resolve path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"message":{"DOI":"10.1000/abc","title":["Resolved"],"issued":{"date-parts":[[2021]]}}}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	record, err := provider.Resolve(context.Background(), discovery.Identifier{DOI: "https://doi.org/10.1000/ABC"})
	if err != nil {
		t.Fatal(err)
	}
	if record.DOI != "10.1000/abc" || record.Title != "Resolved" || record.Year == nil || *record.Year != 2021 {
		t.Fatalf("unexpected record: %+v", record)
	}
	if _, err := provider.Resolve(context.Background(), discovery.Identifier{}); err == nil {
		t.Fatal("expected a DOI requirement")
	}
}

func TestDescriptorReportsDisabledAndApproximateSearch(t *testing.T) {
	descriptor := New(Config{}).Describe()
	if descriptor.Available || descriptor.DisabledReason == "" {
		t.Fatalf("unexpected descriptor: %+v", descriptor)
	}
	raw, err := json.Marshal(descriptor.Capabilities)
	if err != nil || !strings.Contains(string(raw), `"boolean_operators":false`) || !strings.Contains(string(raw), `"language_filter":false`) {
		t.Fatalf("capability contract changed: %s %v", raw, err)
	}
	if caps := descriptor.Capabilities; !caps.ResolveByDOI || caps.ResolveByID {
		t.Fatalf("resolve capabilities = %+v, want DOI only", caps)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func paramsOf(translated discovery.TranslatedQuery) map[string]string {
	params := map[string]string{}
	for _, param := range translated.Params {
		params[param.Name] = param.Value
	}
	return params
}

func hasNote(notes []string, fragment string) bool {
	for _, note := range notes {
		if strings.Contains(note, fragment) {
			return true
		}
	}
	return false
}

func TestTranslateTypesAndSort(t *testing.T) {
	provider := New(Config{Enabled: true})
	base := func() discovery.Query {
		return discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"uav"}}}}
	}

	query := base()
	query.Types = []string{"article", "dataset"}
	query.Sort = "most_cited"
	translated, err := provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Applied, "types") || !contains(translated.Applied, "sort") {
		t.Fatalf("applied = %+v, want types and sort", translated.Applied)
	}
	params := paramsOf(translated)
	if params["filter"] != "type:journal-article,type:dataset" {
		t.Fatalf("filter = %q, want repeated type entries", params["filter"])
	}
	if params["sort"] != "is-referenced-by-count" || params["order"] != "desc" {
		t.Fatalf("sort params = %+v, want is-referenced-by-count/desc", params)
	}

	query = base()
	query.Sort = "relevance"
	translated, err = provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Applied, "sort") || paramsOf(translated)["sort"] != "relevance" {
		t.Fatalf("relevance not applied: %+v params=%+v", translated, translated.Params)
	}

	// preprint has no exact Crossref type (posted-content is broader and
	// its subtype is unfilterable) and review has none at all; either
	// blocks the whole dimension with no partial filter.
	for _, types := range [][]string{{"preprint"}, {"article", "review"}} {
		query := base()
		query.Types = types
		translated, err := provider.Translate(query)
		if err != nil {
			t.Fatal(err)
		}
		if !contains(translated.Unapplied, "types") || contains(translated.Applied, "types") {
			t.Fatalf("types %v: applied=%+v unapplied=%+v", types, translated.Applied, translated.Unapplied)
		}
		if strings.Contains(paramsOf(translated)["filter"], "type:") {
			t.Fatalf("types %v sent a partial type filter: %q", types, paramsOf(translated)["filter"])
		}
	}

	// newest would need a date sort, which Crossref rejects with
	// cursors; the adapter always cursor-pages, so it is unapplied and
	// no sort param is sent.
	query = base()
	query.Sort = "newest"
	translated, err = provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Unapplied, "sort") || contains(translated.Applied, "sort") {
		t.Fatalf("newest: applied=%+v unapplied=%+v", translated.Applied, translated.Unapplied)
	}
	if _, sent := paramsOf(translated)["sort"]; sent {
		t.Fatalf("newest sent a sort param: %+v", paramsOf(translated))
	}
	if !hasNote(translated.Notes, "cursor") {
		t.Fatalf("expected a cursor note for newest: %+v", translated.Notes)
	}

	query = base()
	query.Sort = "oldest"
	translated, err = provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Unapplied, "sort") {
		t.Fatalf("unknown preset not unapplied: %+v", translated.Unapplied)
	}

	// No types or sort requested reports neither dimension.
	translated, err = provider.Translate(base())
	if err != nil {
		t.Fatal(err)
	}
	if contains(translated.Applied, "types") || contains(translated.Applied, "sort") ||
		contains(translated.Unapplied, "types") || contains(translated.Unapplied, "sort") {
		t.Fatalf("absent dimensions reported: applied=%+v unapplied=%+v", translated.Applied, translated.Unapplied)
	}
}

func TestFetchSendsTypeFilterAndSortOnEveryCursorPage(t *testing.T) {
	var requests []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		requests = append(requests, query)
		if query.Get("cursor") == "*" {
			_, _ = w.Write([]byte(`{"message":{"total-results":2,"next-cursor":"page-2","items":[{"DOI":"10.1/one","title":["One"]},{"DOI":"10.1/two","title":["Two"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"message":{"total-results":2,"next-cursor":"page-3","items":[{"DOI":"10.1/three","title":["Three"]}]}}`))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	query := discovery.Query{
		Concepts: []discovery.Concept{{Terms: []string{"uav"}}},
		Types:    []string{"article"}, Sort: "most_cited",
	}
	translated, err := provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !batch.HasMore {
		t.Fatalf("expected a second page: %+v", batch)
	}
	if _, err := provider.Fetch(context.Background(), translated, batch.Next, 2); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	for i, seen := range requests {
		if !strings.Contains(seen.Get("filter"), "type:journal-article") {
			t.Fatalf("page %d filter = %q, want type:journal-article", i, seen.Get("filter"))
		}
		if seen.Get("sort") != "is-referenced-by-count" || seen.Get("order") != "desc" {
			t.Fatalf("page %d sort/order not resent: %v", i, seen)
		}
	}
}
