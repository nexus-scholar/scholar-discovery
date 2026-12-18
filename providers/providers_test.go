package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers/arxiv"
	"github.com/nexus-scholar/scholar-discovery/providers/biorxiv"
	"github.com/nexus-scholar/scholar-discovery/providers/crossref"
	"github.com/nexus-scholar/scholar-discovery/providers/openalex"
	"github.com/nexus-scholar/scholar-discovery/providers/pubmed"
	"github.com/nexus-scholar/scholar-discovery/providers/semanticscholar"
)

func TestNewRegistersEveryProviderInPlanOrder(t *testing.T) {
	registry := New(Config{})
	want := []string{"openalex", "crossref", "semanticscholar", "arxiv", "pubmed", "biorxiv"}
	got := registry.Keys()
	if len(got) != len(want) {
		t.Fatalf("providers = %v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("providers = %v, want %v", got, want)
		}
	}
	for _, descriptor := range registry.Descriptors() {
		if descriptor.Available {
			t.Fatalf("live access was enabled without configuration: %+v", descriptor)
		}
	}
}

func TestBioRxivIsRegisteredButNotADefaultProvider(t *testing.T) {
	registry := New(Config{})
	if _, ok := registry.Provider("biorxiv"); !ok {
		t.Fatal("bioRxiv was not registered for explicit selection")
	}
	want := []string{"openalex", "crossref", "semanticscholar", "arxiv", "pubmed"}
	got := registry.DefaultKeys()
	if len(got) != len(want) {
		t.Fatalf("default providers = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("default providers = %v, want %v", got, want)
		}
	}
}

func TestPubMedAPIKeyIsWiredThroughProvidersConfig(t *testing.T) {
	registry := New(Config{PubMedAPIKey: func() string { return "test-key" }})
	for _, descriptor := range registry.Descriptors() {
		if descriptor.Key == "pubmed" {
			if descriptor.Credential != "present" {
				t.Fatalf("pubmed credential = %q, want present", descriptor.Credential)
			}
			return
		}
	}
	t.Fatal("pubmed provider was not registered")
}

// A zero-value adapter (constructed without New, so its HTTP client and
// BaseURL are unset) must not panic: Fetch reaches the httpx nil-client
// fallback and fails as a transport error against the empty base URL.
func TestZeroValueProvidersFetchDoesNotPanic(t *testing.T) {
	providers := []discovery.Provider{
		&openalex.Provider{},
		&crossref.Provider{},
		&semanticscholar.Provider{},
		&arxiv.Provider{},
		&pubmed.Provider{},
		&biorxiv.Provider{},
	}
	query := discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"science"}}}}
	for _, provider := range providers {
		descriptor := provider.Describe()
		translated, err := provider.Translate(query)
		if err != nil {
			t.Fatalf("%s: Translate(zero value) error = %v", descriptor.Key, err)
		}
		if _, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 10); err == nil {
			t.Errorf("%s: zero-value Fetch succeeded with an empty BaseURL, want a transport error", descriptor.Key)
		}
	}
}

func TestBudgetedClientsAreIsolatedFromEachOtherAndTheCaller(t *testing.T) {
	base := &http.Client{}
	first := budgeted(base, time.Second, 0)
	second := budgeted(base, time.Second, 0)
	if base.Transport != nil {
		t.Fatal("the caller's client was mutated")
	}
	if first == second || first.Transport == second.Transport {
		t.Fatal("providers share one request budget")
	}
}

func TestBudgetedKeepsCallerSettings(t *testing.T) {
	base := &http.Client{Timeout: 5 * time.Second}
	client := budgeted(base, time.Second, 0)
	if client.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v", client.Timeout)
	}
	if base.Transport != nil {
		t.Fatal("the caller's client was mutated")
	}
}

func TestBudgetedAppliesConfiguredTimeoutToTheCopyOnly(t *testing.T) {
	if client := budgeted(nil, time.Second, 3*time.Second); client.Timeout != 3*time.Second {
		t.Fatalf("timeout = %v, want configured 3s over the default", client.Timeout)
	}
	if client := budgeted(nil, time.Second, 0); client.Timeout != defaultHTTPTimeout {
		t.Fatalf("timeout = %v, want default %v", client.Timeout, defaultHTTPTimeout)
	}
	base := &http.Client{Timeout: 5 * time.Second}
	client := budgeted(base, time.Second, 2*time.Second)
	if client.Timeout != 2*time.Second {
		t.Fatalf("timeout = %v, want configured 2s", client.Timeout)
	}
	if base.Timeout != 5*time.Second {
		t.Fatalf("caller's timeout was mutated to %v", base.Timeout)
	}
}

func TestBaseURLsRouteProvidersToOverrides(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","message":{"total-results":1,"items":[{"DOI":"10.1000/test","title":["Override Works"]}]}}`))
	}))
	defer server.Close()

	registry := New(Config{
		Live:      true,
		BaseURLs:  map[string]string{"crossref": server.URL},
		Intervals: map[string]time.Duration{"crossref": 0},
	})
	engine := discovery.NewEngine(registry)
	plan, err := engine.Plan(discovery.Request{
		Purpose:   discovery.PurposeExploratory,
		Providers: []string{"crossref"},
		Query:     discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"override"}}}},
		Limit:     5,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 1 || result.Records[0].DOI != "10.1000/test" {
		t.Fatalf("records = %+v (status %s, legs %+v)", result.Records, result.Status, result.Legs)
	}
}
