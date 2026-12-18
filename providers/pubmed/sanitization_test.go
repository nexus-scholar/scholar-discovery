package pubmed

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCollapseStripsControlsAndBidi(t *testing.T) {
	if got := collapse("a\x00 b\u202E\tc\x7f\u2066d"); got != "a b cd" {
		t.Fatalf("collapse = %q, want %q", got, "a b cd")
	}
}

func TestFlattenShortensAndCleansMapKey(t *testing.T) {
	longKey := strings.Repeat("k", 200) + "\x00\u202E"
	out := flatten("warning", map[string]json.RawMessage{longKey: json.RawMessage(`["heads up"]`)})
	if len(out) != 1 {
		t.Fatalf("flatten = %+v", out)
	}
	want := "PubMed warning " + shorten(collapse(longKey), 160) + ": heads up"
	if out[0] != want {
		t.Fatalf("flatten warning = %q, want %q", out[0], want)
	}
	if strings.ContainsAny(out[0], "\x00\u202E") {
		t.Fatalf("warning key controls survived: %q", out[0])
	}
	if got := utf8.RuneCountInString(out[0]); got > len("PubMed warning : heads up")+163 {
		t.Fatalf("warning key not shortened: %d runes", got)
	}
}

func TestFlattenCleansWarningValues(t *testing.T) {
	out := flatten("error", map[string]json.RawMessage{"limit": json.RawMessage(`["val\u0000ue\u202E here"]`)})
	if len(out) != 1 {
		t.Fatalf("flatten = %+v", out)
	}
	if strings.ContainsAny(out[0], "\x00\u202E") {
		t.Fatalf("warning value controls survived: %q", out[0])
	}
	if !strings.Contains(out[0], "value here") {
		t.Fatalf("warning = %q, want cleaned value", out[0])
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
