package httpx

import "testing"

func TestNormalizeBaseURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"https unchanged", "https://api.example.org", "https://api.example.org"},
		{"https trailing slashes trimmed", "https://api.example.org///", "https://api.example.org"},
		{"http upgraded", "http://api.example.org", "https://api.example.org"},
		{"http with path upgraded and trimmed", "http://api.example.org/graph/v1/", "https://api.example.org/graph/v1"},
		{"uppercase http upgraded", "HTTP://api.example.org", "https://api.example.org"},
		{"loopback ipv4 kept", "http://127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"loopback ipv4 trailing slash trimmed", "http://127.0.0.1:8080/", "http://127.0.0.1:8080"},
		{"localhost kept", "http://localhost:8080/", "http://localhost:8080"},
		{"localhost case-insensitive kept", "http://LOCALHOST:8080", "http://LOCALHOST:8080"},
		{"loopback ipv6 kept", "http://[::1]:8080", "http://[::1]:8080"},
		{"empty stays empty", "", ""},
		{"scheme-less unchanged apart from trim", "api.example.org/", "api.example.org"},
		{"non-http scheme unchanged", "ftp://api.example.org/", "ftp://api.example.org"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeBaseURL(tc.raw); got != tc.want {
				t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
