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
