// Fuzz target for Retry-After header parsing (untrusted header text).
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./providers/httpx/ -run '^$' -fuzz FuzzParseRetryAfter -fuzztime 30s
package httpx

import (
	"testing"
	"time"
)

func FuzzParseRetryAfter(f *testing.F) {
	f.Add("2", 0)
	f.Add(" 3 ", 0)
	f.Add("+4", 0)
	f.Add("-5", 0)
	f.Add("", 0)
	f.Add("soon", 0)
	f.Add("Fri, 18 Dec 2026 12:01:30 GMT", 0)
	f.Add("99999999999999999999999999", 0)
	f.Add("Mon, 99 Dec 2026 99:99:99 GMT", 0)
	f.Add("90", -120)

	f.Fuzz(func(t *testing.T, value string, offsetSeconds int) {
		now := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
		got := parseRetryAfter(value, now.Add(time.Duration(offsetSeconds)*time.Second))
		if got < 0 {
			t.Fatalf("parseRetryAfter(%q) = %v, want a non-negative wait", value, got)
		}
	})
}
