package openalex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

	// Out-of-vocabulary tokens/presets are rejected by Query.Validate before
	// translation. OpenAlex maps every in-vocabulary type token, so the
	// whole-dimension Unapplied path is unreachable for Types here; the
	// closed vocabulary is the guard (see core contract tests).
	query = base()
	query.Types = []string{"article", "bogus"}
	query.Sort = "oldest"
	if _, err := provider.Translate(query); err == nil {
		t.Fatal("expected validation error for out-of-vocabulary type/sort")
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

func TestRebuildAbstract(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	for _, tc := range []struct {
		name  string
		index map[string][]int
		want  string
	}{
		{"nil index", nil, ""},
		{"empty index", map[string][]int{}, ""},
		{"no positions", map[string][]int{"a": nil}, ""},
		{"only negative positions", map[string][]int{"a": {-3, -1}}, ""},
		{"legitimate contiguous", map[string][]int{
			"Weed": {0}, "segmentation": {1}, "with": {2}, "UAVs": {3},
		}, "Weed segmentation with UAVs"},
		{"positions out of order", map[string][]int{
			"world": {1}, "hello": {0},
		}, "hello world"},
		{"repeated word", map[string][]int{
			"a": {2, 0}, "b": {1},
		}, "a b a"},
		{"negative positions ignored", map[string][]int{
			"a": {-1, 0}, "b": {1},
		}, "a b"},
		{"small gap joins present words", map[string][]int{
			"a": {0}, "c": {2},
		}, "a c"},
		{"duplicate position same word", map[string][]int{
			"a": {0, 0}, "b": {1},
		}, "a b"},
		{"highest at span cap", map[string][]int{"x": {10_000}}, "x"},
		{"huge position", map[string][]int{"x": {1_000_000_000}}, ""},
		{"max int position", map[string][]int{"x": {maxInt}}, ""},
		{"sparse huge gap", map[string][]int{
			"a": {0}, "b": {1_000_000},
		}, ""},
		{"just beyond span cap", map[string][]int{"x": {10_001}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rebuildAbstract(tc.index); got != tc.want {
				t.Fatalf("rebuildAbstract(%v) = %q, want %q", tc.index, got, tc.want)
			}
		})
	}
}

func TestRebuildAbstractDuplicatePositionAcrossWords(t *testing.T) {
	// Either word may win the contested position (map iteration order, as
	// before); the result must be exactly one of them, never both or garbled.
	got := rebuildAbstract(map[string][]int{"a": {0}, "b": {0}})
	if got != "a" && got != "b" {
		t.Fatalf("rebuildAbstract(duplicate position) = %q, want %q or %q", got, "a", "b")
	}
}

func TestRebuildAbstractLongDenseIndexBeyondSpanCap(t *testing.T) {
	// A genuinely long index passes on its entry count (highest <=
	// 4*totalPositions) even though it exceeds the tiny-index span cap.
	const n = 20_000
	index := make(map[string][]int, n)
	var want strings.Builder
	for i := 0; i < n; i++ {
		word := "word" + strconv.Itoa(i)
		index[word] = []int{i}
		if i > 0 {
			want.WriteByte(' ')
		}
		want.WriteString(word)
	}
	if got := rebuildAbstract(index); got != want.String() {
		t.Fatalf("rebuildAbstract(long dense index) mismatch: got %d bytes, want %d", len(got), want.Len())
	}
}

func TestRebuildAbstractSpanRelativeToEntryCount(t *testing.T) {
	// 3,000 entries (positions 0..2998 plus one claimed highest) give a
	// bound of max(10,000, 4*3,000) = 12,000: exactly at it passes, one
	// beyond it drops the abstract.
	build := func(highest int) map[string][]int {
		index := make(map[string][]int, 3000)
		for i := 0; i < 2999; i++ {
			index["word"+strconv.Itoa(i)] = []int{i}
		}
		index["last"] = []int{highest}
		return index
	}
	if got := rebuildAbstract(build(12_000)); got == "" || !strings.HasSuffix(got, " last") {
		t.Fatalf("highest at 4*total bound: got %d bytes, want full abstract ending in %q", len(got), " last")
	}
	if got := rebuildAbstract(build(12_001)); got != "" {
		t.Fatalf("highest beyond 4*total bound: got %d bytes, want dropped abstract", len(got))
	}
}

func TestRebuildAbstractJoinAmplificationDropped(t *testing.T) {
	// One 20,000-byte word at 2,000 positions would join to ~40 MB from a
	// ~29 KB payload (span passes: highest 1999 <= 4*2000). The byte budget
	// must drop it before allocating. A modest repeat stays intact.
	longWord := strings.Repeat("x", 20_000)
	positions := make([]int, 2000)
	for i := range positions {
		positions[i] = i
	}
	if got := rebuildAbstract(map[string][]int{longWord: positions}); got != "" {
		t.Fatalf("amplified rebuild = %d bytes, want dropped abstract", len(got))
	}
	small := rebuildAbstract(map[string][]int{longWord: positions[:40]})
	if len(small) != 40*len(longWord)+39 {
		t.Fatalf("modest repeat = %d bytes, want %d", len(small), 40*len(longWord)+39)
	}
}

func TestFetchDropsAbstractWithPathologicalPosition(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"meta":{"count":1},"results":[` +
			`{"id":"https://openalex.org/W999","title":"Bomb abstract",` +
			`"abstract_inverted_index":{"x":[1000000000]},"type":"article"}]}`))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	batch, err := provider.Fetch(context.Background(), discovery.TranslatedQuery{Provider: Key}, discovery.Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 1 {
		t.Fatalf("records = %d, want 1", len(batch.Records))
	}
	if got := batch.Records[0].Abstract; got != "" {
		t.Fatalf("abstract = %q, want %q (pathological position dropped)", got, "")
	}
	if batch.Records[0].Title != "Bomb abstract" {
		t.Fatalf("record mangled alongside dropped abstract: %+v", batch.Records[0])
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
