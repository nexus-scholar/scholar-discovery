package biorxiv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestCollapseStripsControlsAndBidi(t *testing.T) {
	if got := collapse("a\x00 b\u202E\tc\x7f\u2066d"); got != "a b cd" {
		t.Fatalf("collapse = %q, want %q", got, "a b cd")
	}
}

func TestEscapeDOIEncodesDotSegments(t *testing.T) {
	cases := map[string]string{
		"10.1/../../authors/W1": "10.1/%2E%2E/%2E%2E/authors/W1",
		"./a/../b":              "%2E/a/%2E%2E/b",
		"10.1101/abc":           "10.1101/abc",
	}
	for raw, want := range cases {
		if got := escapeDOI(raw); got != want {
			t.Fatalf("escapeDOI(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestResolveTraversalDOIStaysEscapedOnWire(t *testing.T) {
	var escapedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escapedPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"messages":[{"status":"ok","count":1,"total":"1"}],"collection":[` +
			entryFixture("10.1/x", "T", "2024-01-02", "Abstract") + `]}`))
	}))
	defer server.Close()
	provider := New(Config{Enabled: true, BaseURL: server.URL})
	// NormalizeDOI lowercases the DOI, hence the lowercase w1 on the wire.
	if _, err := provider.Resolve(context.Background(), discovery.Identifier{DOI: "10.1/../../authors/W1"}); err != nil {
		t.Fatal(err)
	}
	want := "/details/biorxiv/10.1/%2E%2E/%2E%2E/authors/w1/na/json"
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
