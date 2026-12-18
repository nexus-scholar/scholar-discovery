package arxiv

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCollapseStripsControlsAndBidi(t *testing.T) {
	if got := collapse("a\x00 b\u202E\tc\x7f\u2066d"); got != "a b cd" {
		t.Fatalf("collapse = %q, want %q", got, "a b cd")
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
