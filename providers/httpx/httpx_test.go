package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"delta seconds", "2", 2 * time.Second},
		{"delta seconds with spaces", " 3 ", 3 * time.Second},
		{"delta seconds plus sign", "+4", 4 * time.Second},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"missing", "", 0},
		{"blank", "   ", 0},
		{"garbage word", "soon", 0},
		{"fractional delta", "1.5", 0},
		{"delta with suffix", "2s", 0},
		{"http date future", now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{"http date rfc850 future", now.Add(45 * time.Second).Format(time.RFC850), 45 * time.Second},
		{"http date in past", now.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"garbage date", "Mon, 99 Dec 2026 99:99:99 GMT", 0},
		{"huge delta within int64 saturates on multiply", "9999999999", time.Duration(math.MaxInt64)},
		{"huge delta beyond int64 saturates", "99999999999999999999999999", time.Duration(math.MaxInt64)},
		{"huge negative delta", "-99999999999999999999999999", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseRetryAfter(tc.value, now); got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestGetAttachesRetryAfterHint(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		header    string // empty means no Retry-After header is sent
		wantCode  string
		wantHint  time.Duration
		approx    bool // hint is checked within a window (HTTP-date case)
		retryable bool
	}{
		{"429 delta seconds", http.StatusTooManyRequests, "2", discovery.CodeRateLimited, 2 * time.Second, false, true},
		{"503 delta seconds", http.StatusServiceUnavailable, "7", discovery.CodeTemporary, 7 * time.Second, false, true},
		// A hint is attached on any error status, not filtered to retryable
		// ones; the engine still refuses to retry a non-retryable error.
		{"400 delta seconds", http.StatusBadRequest, "5", discovery.CodeBadRequest, 5 * time.Second, false, false},
		{"429 no header", http.StatusTooManyRequests, "", discovery.CodeRateLimited, 0, false, true},
		{"429 garbage header", http.StatusTooManyRequests, "whenever", discovery.CodeRateLimited, 0, false, true},
		{"429 negative header", http.StatusTooManyRequests, "-30", discovery.CodeRateLimited, 0, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("do-not-leak-this-body"))
			}))
			defer server.Close()
			_, err := Get(context.Background(), server.Client(), "test", server.URL, nil)
			var failure *discovery.ProviderError
			if !errors.As(err, &failure) {
				t.Fatalf("err = %v, want *discovery.ProviderError", err)
			}
			if failure.Code != tc.wantCode || failure.Status != tc.status || failure.Retryable != tc.retryable {
				t.Fatalf("failure = %+v, want code %s status %d retryable %v", failure, tc.wantCode, tc.status, tc.retryable)
			}
			if failure.RetryAfter != tc.wantHint {
				t.Fatalf("RetryAfter = %v, want %v", failure.RetryAfter, tc.wantHint)
			}
			// Neither the body nor the raw header text may reach the error.
			if strings.Contains(failure.Message, "do-not-leak") || strings.Contains(failure.Error(), "do-not-leak") {
				t.Fatalf("error leaks the response body: %+v", failure)
			}
			raw, marshalErr := json.Marshal(failure)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			if strings.Contains(string(raw), "do-not-leak") {
				t.Fatalf("serialized error leaks the response body: %s", raw)
			}
			wantMS := tc.wantHint.Milliseconds()
			if wantMS > 0 && !strings.Contains(string(raw), `"retry_after_ms":`+strconv.FormatInt(wantMS, 10)) {
				t.Fatalf("serialized error = %s, want retry_after_ms:%d", raw, wantMS)
			}
			if wantMS == 0 && strings.Contains(string(raw), "retry_after") {
				t.Fatalf("serialized error = %s, want no retry_after field", raw)
			}
		})
	}

	t.Run("503 http date", func(t *testing.T) {
		when := time.Now().Add(3 * time.Second).UTC().Truncate(time.Second)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", when.Format(http.TimeFormat))
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		_, err := Get(context.Background(), server.Client(), "test", server.URL, nil)
		var failure *discovery.ProviderError
		if !errors.As(err, &failure) {
			t.Fatalf("err = %v, want *discovery.ProviderError", err)
		}
		if failure.RetryAfter <= time.Second || failure.RetryAfter > 3*time.Second {
			t.Fatalf("RetryAfter = %v, want between 1s and 3s for an HTTP-date ~3s ahead", failure.RetryAfter)
		}
	})
}

func TestResponseErrorKeepsExistingShape(t *testing.T) {
	failure := ResponseError("test", http.StatusTooManyRequests)
	if failure.Code != discovery.CodeRateLimited || !failure.Retryable || failure.Status != 429 || failure.RetryAfter != 0 {
		t.Fatalf("ResponseError(429) = %+v, want rate_limited retryable with no hint", failure)
	}
	if got := ResponseError("test", http.StatusInternalServerError); got.Code != discovery.CodeTemporary || !got.Retryable {
		t.Fatalf("ResponseError(500) = %+v, want temporary retryable", got)
	}
}

// redirectTarget is an httptest server that records whether it was reached
// at all: for refused redirects the assertion is that it received nothing.
type redirector struct {
	target string
	hits   atomic.Int64
}

func (r *redirector) handler(w http.ResponseWriter, req *http.Request) {
	r.hits.Add(1)
	http.Redirect(w, req, r.target, http.StatusFound)
}

func TestGetRefusesCrossHostRedirectForCredentialedRequests(t *testing.T) {
	cases := []struct {
		name    string
		suffix  string
		headers http.Header
	}{
		{"api_key query", "?api_key=secret-key", nil},
		{"email query", "?email=lab@example.org", nil},
		{"x-api-key header", "", http.Header{"x-api-key": []string{"secret-key"}}},
		{"authorization header", "", http.Header{"Authorization": []string{"Bearer secret-token"}}},
		{"cookie header", "", http.Header{"Cookie": []string{"session=secret-cookie"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var targetHits atomic.Int64
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer target.Close()
			first := &redirector{target: target.URL + "/final"}
			server := httptest.NewServer(http.HandlerFunc(first.handler))
			defer server.Close()

			client := &http.Client{}
			_, err := Get(context.Background(), client, "test", server.URL+tc.suffix, tc.headers)
			var failure *discovery.ProviderError
			if !errors.As(err, &failure) {
				t.Fatalf("err = %v, want *discovery.ProviderError", err)
			}
			if failure.Code != discovery.CodeBadRequest || failure.Retryable {
				t.Fatalf("failure = %+v, want non-retryable bad_request", failure)
			}
			if strings.Contains(failure.Message, "secret") || strings.Contains(failure.Message, "example.org") {
				t.Fatalf("error leaks credential material: %q", failure.Message)
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("second host received %d requests, want 0 (no key material may reach it)", got)
			}
			if client.CheckRedirect != nil {
				t.Fatal("Get mutated the caller's client CheckRedirect")
			}
		})
	}
}

func TestGetAllowsSameHostRedirectForCredentialedRequests(t *testing.T) {
	var mu sync.Mutex
	var sawReferer, sawAPIKey, sawHeader string
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/final?api_key=secret-key", http.StatusFound)
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		sawReferer = req.Header.Get("Referer")
		sawAPIKey = req.URL.Query().Get("api_key")
		sawHeader = req.Header.Get("x-api-key")
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	body, err := Get(context.Background(), server.Client(), "test",
		server.URL+"/start?api_key=secret-key",
		http.Header{"x-api-key": []string{"header-key"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{}` {
		t.Fatalf("body = %s, want {}", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if sawAPIKey != "secret-key" {
		t.Fatalf("same-host final handler api_key = %q, want preserved %q", sawAPIKey, "secret-key")
	}
	if sawHeader != "header-key" {
		t.Fatalf("same-host final handler x-api-key = %q, want preserved %q", sawHeader, "header-key")
	}
	// Verified empirically on go1.27: Go fills Referer before calling
	// CheckRedirect, so deleting it there keeps it off the wire.
	if sawReferer != "" {
		t.Fatalf("same-host final handler Referer = %q, want stripped (prior URL carries api_key)", sawReferer)
	}
}

func TestGetRefusesHTTPSDowngradeForCredentialedRequests(t *testing.T) {
	t.Run("https server redirecting to http", func(t *testing.T) {
		var targetHits atomic.Int64
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetHits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer target.Close()
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, target.URL+"/final", http.StatusFound)
		}))
		defer server.Close()

		_, err := Get(context.Background(), server.Client(), "test", server.URL+"?api_key=secret-key", nil)
		var failure *discovery.ProviderError
		if !errors.As(err, &failure) || failure.Code != discovery.CodeBadRequest || failure.Retryable {
			t.Fatalf("err = %v, want non-retryable bad_request ProviderError", err)
		}
		if got := targetHits.Load(); got != 0 {
			t.Fatalf("http target received %d requests, want 0", got)
		}
	})

	// Same-host downgrade cannot be staged with two httptest servers (the
	// port differs, so it is also cross-host); exercise the policy directly.
	t.Run("same host downgrade refused by policy", func(t *testing.T) {
		guarded := redirectGuardClient(&http.Client{}, true)
		previous, err := http.NewRequest(http.MethodGet, "https://example.org/start?api_key=secret-key", nil)
		if err != nil {
			t.Fatal(err)
		}
		next, err := http.NewRequest(http.MethodGet, "http://example.org/final", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := guarded.CheckRedirect(next, []*http.Request{previous}); !errors.Is(err, errRedirectRefused) {
			t.Fatalf("CheckRedirect err = %v, want errRedirectRefused", err)
		}
		// https -> https on the same host is allowed, with Referer stripped.
		secure, err := http.NewRequest(http.MethodGet, "https://example.org/final", nil)
		if err != nil {
			t.Fatal(err)
		}
		secure.Header.Set("Referer", previous.URL.String())
		if err := guarded.CheckRedirect(secure, []*http.Request{previous}); err != nil {
			t.Fatalf("same-host https CheckRedirect err = %v, want nil", err)
		}
		if got := secure.Header.Get("Referer"); got != "" {
			t.Fatalf("Referer after policy = %q, want stripped", got)
		}
	})
}

func TestGetAllowsCrossHostRedirectWithoutCredentials(t *testing.T) {
	var targetHits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()
	first := &redirector{target: target.URL + "/final"}
	server := httptest.NewServer(http.HandlerFunc(first.handler))
	defer server.Close()

	body, err := Get(context.Background(), &http.Client{}, "test", server.URL+"?q=terms", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %s", body)
	}
	if got := targetHits.Load(); got != 1 {
		t.Fatalf("target hits = %d, want 1 (non-credentialed cross-host compat)", got)
	}
}

func TestGetHonoursCallerCheckRedirect(t *testing.T) {
	t.Run("ErrUseLastResponse surfaces the redirect response", func(t *testing.T) {
		var finalHits atomic.Int64
		mux := http.NewServeMux()
		mux.HandleFunc("/start", func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, "/final", http.StatusFound)
		})
		mux.HandleFunc("/final", func(w http.ResponseWriter, _ *http.Request) {
			finalHits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		})
		server := httptest.NewServer(mux)
		defer server.Close()

		client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		_, err := Get(context.Background(), client, "test", server.URL+"/start", nil)
		var failure *discovery.ProviderError
		if !errors.As(err, &failure) || failure.Status != http.StatusFound {
			t.Fatalf("err = %v, want ProviderError with status 302", err)
		}
		if got := finalHits.Load(); got != 0 {
			t.Fatalf("final handler hits = %d, want 0", got)
		}
	})

	t.Run("caller refusal is respected", func(t *testing.T) {
		var calls atomic.Int32
		first := &redirector{target: "/final"}
		server := httptest.NewServer(http.HandlerFunc(first.handler))
		defer server.Close()
		client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			calls.Add(1)
			return errors.New("caller says no")
		}}
		if _, err := Get(context.Background(), client, "test", server.URL+"/start", nil); err == nil {
			t.Fatal("err = nil, want caller refusal to surface as an error")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("caller CheckRedirect calls = %d, want 1", got)
		}
	})

	t.Run("credential policy still applies after caller allows", func(t *testing.T) {
		var targetHits atomic.Int64
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetHits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer target.Close()
		first := &redirector{target: target.URL + "/final"}
		server := httptest.NewServer(http.HandlerFunc(first.handler))
		defer server.Close()

		var calls atomic.Int32
		client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			calls.Add(1)
			return nil
		}}
		_, err := Get(context.Background(), client, "test", server.URL+"?api_key=secret-key", nil)
		var failure *discovery.ProviderError
		if !errors.As(err, &failure) || failure.Code != discovery.CodeBadRequest {
			t.Fatalf("err = %v, want non-retryable bad_request refusal", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("caller CheckRedirect calls = %d, want 1 (called first)", got)
		}
		if got := targetHits.Load(); got != 0 {
			t.Fatalf("second host received %d requests, want 0", got)
		}
	})
}

func TestGetStillCapsRedirectLoopWithoutCallerPolicy(t *testing.T) {
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		http.Redirect(w, req, "/loop", http.StatusFound)
	}))
	defer server.Close()

	// A composed CheckRedirect must not silently drop the stdlib default
	// cap of 10 redirects (which a non-nil CheckRedirect disables).
	if _, err := Get(context.Background(), &http.Client{}, "test", server.URL+"/loop", nil); err == nil {
		t.Fatal("err = nil, want redirect loop to be capped")
	}
	if got := hits.Load(); got > 11 {
		t.Fatalf("server hits = %d, want at most 11 (initial + 10 redirects)", got)
	}
}

// retryAfterProvider is a minimal discovery.Provider whose Fetch goes through
// httpx.Get, so the test exercises header parsing, the typed hint and the
// engine's retry wait end to end against a local server.
type retryAfterProvider struct {
	url   string
	calls atomic.Int64
}

func (p *retryAfterProvider) Describe() discovery.Descriptor {
	return discovery.Descriptor{
		Key: "test", Label: "test", Version: "test-v1", Available: true,
		Purposes:   []string{discovery.PurposeHarvest},
		Credential: "not_required",
		Capabilities: discovery.Capabilities{
			Search: true, MaxPageSize: 10, MaxRecords: 100,
		},
	}
}

func (p *retryAfterProvider) Translate(query discovery.Query) (discovery.TranslatedQuery, error) {
	return discovery.TranslatedQuery{Provider: "test", Query: query.Boolean()}, nil
}

func (p *retryAfterProvider) Fetch(ctx context.Context, _ discovery.TranslatedQuery, _ discovery.Cursor, _ int) (discovery.Batch, error) {
	p.calls.Add(1)
	if _, err := Get(ctx, http.DefaultClient, "test", p.url, nil); err != nil {
		return discovery.Batch{}, err
	}
	total := 1
	return discovery.Batch{
		Records: []discovery.Record{{ProviderID: "1", Title: "Recovered"}},
		Total:   &total,
	}, nil
}

// A 429 carrying Retry-After: 1 must delay the engine's retry by about a
// second (the engine backoff is stubbed to zero here), then succeed.
func TestEngineHonoursRetryAfterFromHTTP429(t *testing.T) {
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("slow down"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	provider := &retryAfterProvider{url: server.URL}
	engine := discovery.NewEngine(discovery.NewRegistry(provider))
	engine.RetryDelay = func(int) time.Duration { return 0 }
	plan, err := engine.Plan(discovery.Request{
		Purpose: discovery.PurposeHarvest,
		Query:   discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"retry after"}}}},
		Limit:   10,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result := engine.Run(context.Background(), plan)
	elapsed := time.Since(started)
	if result.Status != discovery.RunSucceeded || len(result.Records) != 1 {
		t.Fatalf("result = %+v, want succeeded with the recovered record", result)
	}
	if got := provider.calls.Load(); got != 2 {
		t.Fatalf("provider calls = %d, want 2 (429 then success)", got)
	}
	if elapsed < 900*time.Millisecond {
		t.Fatalf("retry happened after %v, want at least ~1s for Retry-After: 1", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("retry took %v, want about 1s", elapsed)
	}
}

func TestGetWithNilClientUsesDefaultClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	body, err := Get(context.Background(), nil, "test", server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %s", body)
	}
}
