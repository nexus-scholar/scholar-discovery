package openalex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

// assertWorksSelect checks the bounded select projection on a works list
// request. The literal is spelled out here, rather than referencing the
// worksSelect constant, so a typo in the constant cannot pass silently.
func assertWorksSelect(t *testing.T, values url.Values) {
	t.Helper()
	const want = "id,doi,title,display_name,publication_year,authorships,abstract_inverted_index,primary_location,best_oa_location,type,open_access,referenced_works"
	if got := values.Get("select"); got != want {
		t.Fatalf("select = %q, want %q", got, want)
	}
}

func queryFixture() discovery.Query {
	from, to := 2018, 2024
	return discovery.Query{
		Concepts: []discovery.Concept{
			{Terms: []string{"weed segmentation", "weed mapping"}, Operator: "OR"},
			{Terms: []string{"uav"}, Operator: "AND"},
		},
		FromYear: &from, ToYear: &to, Languages: []string{"en"}, OpenAccess: true,
	}
}

const worksFixture = `{
  "meta": {"count": 42, "next_cursor": "cursor-2"},
  "results": [
    {
      "id": "https://openalex.org/W123",
      "doi": "https://doi.org/10.1000/ABC",
      "title": "Multispectral weed segmentation",
      "publication_year": 2023,
      "authorships": [
        {"author": {"display_name": "Ada Rossi"}},
        {"author": {"display_name": "Bo Chen"}}
      ],
      "abstract_inverted_index": {"Weed": [0], "segmentation": [1], "with": [2], "UAVs": [3]},
      "primary_location": {"landing_page_url": "https://example.org/article", "source": {"display_name": "Remote Sensing"}},
      "open_access": {"is_oa": true},
      "type": "article"
    },
    {
      "id": "https://openalex.org/W456",
      "title": "Band registration study",
      "publication_year": 2019,
      "authorships": [],
      "abstract_inverted_index": null,
      "open_access": {"is_oa": false},
      "type": "preprint"
    }
  ]
}`

func TestFetchSendsTranslatedFiltersAndNormalizesRecords(t *testing.T) {
	var seen url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/works" {
			t.Errorf("path = %q", r.URL.Path)
		}
		seen = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(worksFixture))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	translated, err := provider.Translate(queryFixture())
	if err != nil {
		t.Fatal(err)
	}
	batch, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	filter := seen.Get("filter")
	for _, want := range []string{
		`title_and_abstract.search:("weed segmentation" OR "weed mapping") AND uav`,
		"from_publication_date:2018-01-01",
		"to_publication_date:2024-12-31",
		"language:en",
		"is_oa:true",
	} {
		if !strings.Contains(filter, want) {
			t.Fatalf("filter %q does not contain %q", filter, want)
		}
	}
	if seen.Get("per-page") != "50" || seen.Get("cursor") != "*" {
		t.Fatalf("unexpected paging params: %v", seen)
	}
	assertWorksSelect(t, seen)
	if seen.Get("api_key") != "" || seen.Get("mailto") != "" {
		t.Fatalf("provider sent an unconfigured credential or contact: %v", seen)
	}
	if !batch.HasMore || batch.Next.Token != "cursor-2" || batch.Total == nil || *batch.Total != 42 {
		t.Fatalf("unexpected batch envelope: %+v", batch)
	}
	if len(batch.Records) != 2 {
		t.Fatalf("records = %d", len(batch.Records))
	}
	first := batch.Records[0]
	if first.Provider != Key || first.ProviderID != "W123" || first.DOI != "10.1000/abc" ||
		first.Title != "Multispectral weed segmentation" || first.Year == nil || *first.Year != 2023 ||
		first.Abstract != "Weed segmentation with UAVs" || first.Venue != "Remote Sensing" ||
		len(first.Authors) != 2 || first.OpenAccess == nil || !*first.OpenAccess || first.URL != "https://example.org/article" {
		t.Fatalf("unexpected record: %+v", first)
	}
	if batch.Records[1].Abstract != "" || batch.Records[1].DOI != "" ||
		batch.Records[1].OpenAccess == nil || *batch.Records[1].OpenAccess {
		t.Fatalf("missing fields were invented: %+v", batch.Records[1])
	}
}

func TestFetchUsesConfiguredCursorAndKey(t *testing.T) {
	var seen url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query()
		_, _ = w.Write([]byte(`{"meta":{"count":0,"next_cursor":null},"results":[]}`))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, APIKey: func() string { return "secret-key" }, BaseURL: server.URL})
	translated, _ := provider.Translate(discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"uav"}}}})
	if _, err := provider.Fetch(context.Background(), translated, discovery.Cursor{Token: "next"}, 10); err != nil {
		t.Fatal(err)
	}
	if seen.Get("cursor") != "next" || seen.Get("api_key") != "secret-key" {
		t.Fatalf("cursor or key not sent: %v", seen)
	}
	assertWorksSelect(t, seen)
	if seen.Get("mailto") != "" {
		t.Fatal("OpenAlex must not receive a contact email")
	}
}

func TestFetchMapsProviderFailures(t *testing.T) {
	for _, tc := range []struct {
		status    int
		code      string
		retryable bool
	}{
		{http.StatusUnauthorized, discovery.CodeAuth, false},
		{http.StatusTooManyRequests, discovery.CodeRateLimited, true},
		{http.StatusBadGateway, discovery.CodeTemporary, true},
		{http.StatusBadRequest, discovery.CodeBadRequest, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
		}))
		provider := New(Config{Enabled: true, BaseURL: server.URL})
		_, err := provider.Fetch(context.Background(), discovery.TranslatedQuery{Provider: Key}, discovery.Cursor{}, 10)
		var failure *discovery.ProviderError
		if !errors.As(err, &failure) || failure.Code != tc.code || failure.Retryable != tc.retryable {
			t.Fatalf("status %d mapped to %+v", tc.status, err)
		}
		server.Close()
	}
}

func TestFetchRejectsMalformedEnvelopes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"unexpected":true}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	_, err := provider.Fetch(context.Background(), discovery.TranslatedQuery{Provider: Key}, discovery.Cursor{}, 10)
	var failure *discovery.ProviderError
	if !errors.As(err, &failure) || failure.Code != discovery.CodeInvalidResponse {
		t.Fatalf("malformed envelope mapped to %+v", err)
	}
}

func TestResolveByDOI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/works/https://doi.org/10.1000/abc") {
			t.Errorf("unexpected resolve path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":"https://openalex.org/W123","doi":"https://doi.org/10.1000/abc","title":"Resolved","publication_year":2020}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	record, err := provider.Resolve(context.Background(), discovery.Identifier{DOI: "10.1000/ABC"})
	if err != nil {
		t.Fatal(err)
	}
	if record.ProviderID != "W123" || record.DOI != "10.1000/abc" || record.Title != "Resolved" {
		t.Fatalf("unexpected resolved record: %+v", record)
	}
	if record.OpenAccess != nil {
		t.Fatalf("missing open_access object must stay unknown, got %v", *record.OpenAccess)
	}
	if _, err := provider.Resolve(context.Background(), discovery.Identifier{}); err == nil {
		t.Fatal("expected an invalid identifier refusal")
	}
}

func TestDescriptorDisablesLiveAccessWithoutConfiguration(t *testing.T) {
	descriptor := New(Config{}).Describe()
	if descriptor.Available || descriptor.DisabledReason == "" || descriptor.Credential != "keyless_shared_budget" {
		t.Fatalf("unexpected descriptor: %+v", descriptor)
	}
	// A blank lookup result is keyless too: key() trims whitespace.
	keyless := New(Config{Enabled: true, APIKey: func() string { return "  " }}).Describe()
	if keyless.Credential != "keyless_shared_budget" {
		t.Fatalf("blank key reported as %q", keyless.Credential)
	}
	withKey := New(Config{Enabled: true, APIKey: func() string { return "secret-key" }}).Describe()
	if !withKey.Available || withKey.Credential != "present" {
		t.Fatalf("unexpected keyed descriptor: %+v", withKey)
	}
	rawDescriptor, err := json.Marshal(withKey)
	if err != nil || strings.Contains(string(rawDescriptor), "secret-key") {
		t.Fatalf("descriptor leaked the configured key: %s %v", rawDescriptor, err)
	}
	raw, err := json.Marshal(withKey.Capabilities)
	if err != nil || !strings.Contains(string(raw), `"boolean_operators":true`) {
		t.Fatalf("capability contract changed: %s %v", raw, err)
	}
	if caps := withKey.Capabilities; !caps.ResolveByDOI || !caps.ResolveByID {
		t.Fatalf("resolve capabilities = %+v, want both set", caps)
	}
}

func TestTranslateTypesAndSort(t *testing.T) {
	provider := New(Config{Enabled: true})
	base := func() discovery.Query {
		return discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"uav"}}}}
	}
	paramsOf := func(translated discovery.TranslatedQuery) map[string]string {
		params := map[string]string{}
		for _, param := range translated.Params {
			params[param.Name] = param.Value
		}
		return params
	}

	query := base()
	query.Types = []string{"article", "review"}
	query.Sort = "newest"
	translated, err := provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Applied, "types") || !contains(translated.Applied, "sort") {
		t.Fatalf("applied = %+v, want types and sort", translated.Applied)
	}
	params := paramsOf(translated)
	if !strings.Contains(params["filter"], "type:article|review") {
		t.Fatalf("filter = %q, want type:article|review", params["filter"])
	}
	if params["sort"] != "publication_date:desc" {
		t.Fatalf("sort param = %q, want publication_date:desc", params["sort"])
	}

	for preset, want := range map[string]string{
		"relevance":  "relevance_score:desc",
		"most_cited": "cited_by_count:desc",
	} {
		query := base()
		query.Sort = preset
		translated, err := provider.Translate(query)
		if err != nil {
			t.Fatal(err)
		}
		if !contains(translated.Applied, "sort") || paramsOf(translated)["sort"] != want {
			t.Fatalf("preset %q translated=%+v params=%+v", preset, translated, translated.Params)
		}
	}

	// An unmappable token blocks the whole dimension: no partial filter.
	query = base()
	query.Types = []string{"article", "bogus"}
	query.Sort = "oldest"
	translated, err = provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Unapplied, "types") || !contains(translated.Unapplied, "sort") {
		t.Fatalf("unapplied = %+v, want types and sort", translated.Unapplied)
	}
	params = paramsOf(translated)
	if strings.Contains(params["filter"], "type:") {
		t.Fatalf("partial type filter sent: %q", params["filter"])
	}
	if _, sent := params["sort"]; sent {
		t.Fatalf("unknown sort preset sent a sort param: %+v", params)
	}
	if !hasNote(translated.Notes, "bogus") {
		t.Fatalf("expected a note naming the unmappable type: %+v", translated.Notes)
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

func TestFetchSendsTypeFilterAndSort(t *testing.T) {
	var seen url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query()
		_, _ = w.Write([]byte(worksFixture))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	query := discovery.Query{
		Concepts: []discovery.Concept{{Terms: []string{"uav"}}},
		Types:    []string{"dataset"}, Sort: "most_cited",
	}
	translated, err := provider.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 10); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen.Get("filter"), "type:dataset") {
		t.Fatalf("filter = %q, want type:dataset", seen.Get("filter"))
	}
	if seen.Get("sort") != "cited_by_count:desc" {
		t.Fatalf("sort = %q, want cited_by_count:desc", seen.Get("sort"))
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

func hasNote(notes []string, fragment string) bool {
	for _, note := range notes {
		if strings.Contains(note, fragment) {
			return true
		}
	}
	return false
}
