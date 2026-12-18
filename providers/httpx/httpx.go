// Package httpx holds the shared, bounded JSON transport used by provider
// adapters. It maps HTTP outcomes to typed provider failures without exposing
// response bodies, request URLs or credentials.
//
// This package is supported public API for custom provider authors (the
// same transport the built-in adapters use); its signatures are part of the
// module's compatibility surface.
package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

const maxBodyBytes = 8 << 20

// NormalizeBaseURL prepares a provider BaseURL for use: it trims trailing
// slashes (the behavior every adapter previously applied locally) and
// upgrades a cleartext http URL to https, so credentials and query keys
// sent to a built-in provider never travel in cleartext by misconfiguration.
// Loopback hosts — localhost, 127.0.0.1 and ::1, which is what local test
// servers use — keep their scheme. Values that do not parse, or whose
// scheme is not http, are returned trimmed but otherwise unchanged; the
// resulting request will fail at transport time rather than being silently
// rewritten to a different endpoint.
func NormalizeBaseURL(raw string) string {
	trimmed := strings.TrimRight(raw, "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.Scheme, "http") {
		return trimmed
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return trimmed
	}
	parsed.Scheme = "https"
	return strings.TrimRight(parsed.String(), "/")
}

// errRedirectRefused marks a redirect refused by the credential policy in
// redirectGuardClient. It carries no URL, host or credential material; Get
// maps it to a non-retryable typed error (retrying the same credentialed
// request would follow the same redirect and be refused again).
var errRedirectRefused = errors.New("credentialed redirect refused")

// credentialParams are the query parameters that carry credentials or contact
// identifiers for the built-in providers (OpenAlex and PubMed api_key,
// Crossref mailto, PubMed email). A request carrying any of them, or an
// x-api-key/Authorization/Cookie header, is credentialed for redirect
// purposes. The header names are also covered for generic Get callers:
// Go's redirect handling copies custom headers to the redirect target and
// strips Authorization only on hostname change, so same-hostname/
// different-port redirects would otherwise leak them.
var credentialParams = []string{"api_key", "mailto", "email"}

func hasCredentials(request *http.Request) bool {
	if request.Header.Get("x-api-key") != "" || request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" {
		return true
	}
	query := request.URL.Query()
	for _, name := range credentialParams {
		if query.Get(name) != "" {
			return true
		}
	}
	return false
}

// redirectGuardClient shallow-copies client and composes its CheckRedirect
// with the credential policy, leaving the caller's client untouched (so a
// client shared via providers.budgeted composes correctly: the copy keeps
// its Transport and any caller CheckRedirect). The caller's CheckRedirect, if
// any, runs first and its error (including http.ErrUseLastResponse) is
// respected verbatim. For credentialed requests the policy then refuses
// https->http downgrades and cross-host redirects, and strips the Referer
// header (which Go would otherwise fill with the full prior URL, query
// included) on allowed same-host redirects. Non-credentialed requests keep
// the default behavior, including the standard-library cap of 10 redirects
// when the caller set no CheckRedirect of their own.
func redirectGuardClient(client *http.Client, credentialed bool) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	guarded := *client
	caller := guarded.CheckRedirect
	guarded.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if caller != nil {
			if err := caller(next, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			// Mirror the stdlib defaultCheckRedirect cap that a non-nil
			// CheckRedirect would otherwise disable.
			return errors.New("stopped after 10 redirects")
		}
		if !credentialed || len(via) == 0 {
			return nil
		}
		if next.URL.Scheme == "http" {
			for _, previous := range via {
				if previous.URL.Scheme == "https" {
					return fmt.Errorf("%w: credentialed request must not downgrade from https to http", errRedirectRefused)
				}
			}
		}
		if !strings.EqualFold(next.URL.Host, via[0].URL.Host) {
			return fmt.Errorf("%w: credentialed request must not redirect to another host", errRedirectRefused)
		}
		// Same-host redirect: the x-api-key header and any query carried by
		// the Location itself remain for the same host, but the Referer
		// must not echo the prior URL (and its api_key/mailto/email query).
		next.Header.Del("Referer")
		return nil
	}
	return &guarded
}

// Get performs a bounded JSON GET. Extra headers carry provider credentials
// that must not appear in the URL; they are applied after the defaults. On an
// error status the returned typed error carries any Retry-After hint from the
// response headers as a parsed duration only — never the raw header value,
// the URL or the response body.
//
// Redirects for credentialed requests (an x-api-key/Authorization/Cookie
// header, or an api_key/mailto/email query parameter) are guarded per
// request: https->http
// downgrades and cross-host redirects are refused with a non-retryable
// bad-request error, and the Referer is stripped on same-host redirects. The
// caller's client is copied, never mutated, and any caller CheckRedirect is
// composed first (see redirectGuardClient).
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
	response, err := redirectGuardClient(client, hasCredentials(request)).Do(request)
	if err != nil {
		if errors.Is(err, errRedirectRefused) {
			return nil, &discovery.ProviderError{Provider: provider, Code: discovery.CodeBadRequest, Message: "the provider attempted a redirect that was refused to protect request credentials"}
		}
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
