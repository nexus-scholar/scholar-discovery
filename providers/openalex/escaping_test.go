package openalex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestEscapeSegmentsEncodesDotSegments(t *testing.T) {
	cases := map[string]string{
		"10.1/../../authors/W1": "10.1/%2E%2E/%2E%2E/authors/W1",
		"./a/../b":              "%2E/a/%2E%2E/b",
		"10.1000/abc":           "10.1000/abc",
		"a b/c":                 "a%20b/c",
	}
	for raw, want := range cases {
		if got := escapeSegments(raw); got != want {
			t.Fatalf("escapeSegments(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestResolveTraversalDOIStaysEscapedOnWire(t *testing.T) {
	var escapedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escapedPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"id":"https://openalex.org/W1","doi":"https://doi.org/10.1/x","title":"T"}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	// NormalizeDOI lowercases the DOI, hence the lowercase w1 on the wire.
	if _, err := provider.Resolve(context.Background(), discovery.Identifier{DOI: "10.1/../../authors/W1"}); err != nil {
		t.Fatal(err)
	}
	want := "/works/https://doi.org/10.1/%2E%2E/%2E%2E/authors/w1"
	if escapedPath != want {
		t.Fatalf("escaped path = %q, want %q", escapedPath, want)
	}
	if strings.Contains(escapedPath, "/../") {
		t.Fatalf("traversal survived on the wire: %q", escapedPath)
	}
}

func TestNewNormalizesBaseURL(t *testing.T) {
	if got := New(Config{Enabled: true, BaseURL: "http://api.example.org///"}).config.BaseURL; got != "https://api.example.org" {
		t.Fatalf("http BaseURL = %q, want upgraded to https", got)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()
	if got := New(Config{Enabled: true, BaseURL: server.URL + "/"}).config.BaseURL; got != server.URL {
		t.Fatalf("loopback BaseURL = %q, want unchanged %q", got, server.URL)
	}
}
