// Package httpx holds the shared, bounded JSON transport used by provider
// adapters. It maps HTTP outcomes to typed provider failures without exposing
// response bodies, request URLs or credentials.
package httpx

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

const maxBodyBytes = 8 << 20

// Get performs a bounded JSON GET. Extra headers carry provider credentials
// that must not appear in the URL; they are applied after the defaults. On an
// error status the returned typed error carries any Retry-After hint from the
// response headers as a parsed duration only — never the raw header value,
// the URL or the response body.
func Get(ctx context.Context, client *http.Client, provider, rawURL string, headers http.Header) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &discovery.ProviderError{Provider: provider, Code: discovery.CodeBadRequest, Message: "could not build the provider request"}
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "scholar-discovery/0")
	for name, values := range headers {
		for _, value := range values {
			request.Header.Set(name, value)
		}
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &discovery.ProviderError{Provider: provider, Code: discovery.CodeNetwork, Message: "the provider could not be reached", Retryable: true}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes+1))
	if err != nil {
		return nil, &discovery.ProviderError{Provider: provider, Code: discovery.CodeNetwork, Message: "the provider response could not be read", Retryable: true}
	}
	if len(body) > maxBodyBytes {
		return nil, &discovery.ProviderError{Provider: provider, Code: discovery.CodeInvalidResponse, Message: "the provider response exceeded the size limit"}
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		failure := ResponseError(provider, response.StatusCode)
		failure.RetryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		return nil, failure
	}
	return body, nil
}

func ResponseError(provider string, status int) *discovery.ProviderError {
	failure := &discovery.ProviderError{Provider: provider, Status: status}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		failure.Code = discovery.CodeAuth
		failure.Message = fmt.Sprintf("%s refused the request credentials (HTTP %d)", provider, status)
	case status == http.StatusTooManyRequests:
		failure.Code = discovery.CodeRateLimited
		failure.Message = fmt.Sprintf("%s rate limited the request (HTTP %d)", provider, status)
		failure.Retryable = true
	case status >= 500:
		failure.Code = discovery.CodeTemporary
		failure.Message = fmt.Sprintf("%s returned a temporary error (HTTP %d)", provider, status)
		failure.Retryable = true
	case status == http.StatusNotFound:
		failure.Code = discovery.CodeNotFound
		failure.Message = fmt.Sprintf("%s returned no result (HTTP %d)", provider, status)
	default:
		failure.Code = discovery.CodeBadRequest
		failure.Message = fmt.Sprintf("%s rejected the request (HTTP %d)", provider, status)
	}
	return failure
}

// parseRetryAfter parses a Retry-After header value — delta-seconds or an
// HTTP-date — into a wait relative to now. It returns zero ("no hint") for a
// missing, malformed, negative or past value. A syntactically valid delta
// too large for a Duration saturates at the maximum Duration instead of
// overflowing; the engine caps any hint per wait, so saturation cannot stall
// a run. The raw header text is never retained.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		const maxSeconds = int64(math.MaxInt64) / int64(time.Second)
		if seconds > maxSeconds {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(seconds) * time.Second
	} else if isDeltaSeconds(value) {
		// Valid digits that overflowed int64: saturate, the engine caps it.
		return time.Duration(math.MaxInt64)
	}
	if when, err := http.ParseTime(value); err == nil {
		if wait := when.Sub(now); wait > 0 {
			return wait
		}
	}
	return 0
}

// isDeltaSeconds reports whether value is an unsigned decimal integer (the
// Retry-After delta-seconds grammar), optionally signed with '+'.
func isDeltaSeconds(value string) bool {
	value = strings.TrimPrefix(value, "+")
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
