// Fuzz targets for untrusted / caller-supplied query and title strings.
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./discovery/ -run '^$' -fuzz FuzzQueryValidate -fuzztime 30s
//	go test ./discovery/ -run '^$' -fuzz FuzzTitleKey -fuzztime 30s
package discovery

import (
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func FuzzQueryValidate(f *testing.F) {
	f.Add("weed segmentation", "OR", "en", "article", "relevance", 2018, 2024)
	f.Add("uav", "AND", "EN", "preprint", "newest", 2020, 2020)
	f.Add("weed,crop: UAV (test)", "bogus", "xx-yy", "bogus", "bogus", 1800, 2100)
	f.Add("", "", "", "", "", 0, 0)
	f.Add("a\tb\nc", "or", "en-US", "review", "most_cited", 2100, 1800)
	f.Add("雜草分割", "AND", "zh", "dataset", "", 1999, 2001)

	f.Fuzz(func(t *testing.T, term, operator, language, pubType, sort string, fromYear, toYear int) {
		q := Query{
			Concepts:  []Concept{{Terms: []string{term, "uav"}, Operator: operator}},
			FromYear:  &fromYear,
			ToYear:    &toYear,
			Languages: []string{language},
			Types:     []string{pubType},
			Sort:      sort,
		}
		_ = q.Validate()

		normalized := q.Normalize()
		if again := normalized.Normalize(); !reflect.DeepEqual(normalized, again) {
			t.Fatalf("Normalize is not idempotent: %+v != %+v", normalized, again)
		}
		_ = q.Boolean()
		_ = normalized.Boolean()

		sanitized, _ := q.Sanitized()
		for _, concept := range sanitized.Concepts {
			for _, cleaned := range concept.Terms {
				if strings.ContainsAny(cleaned, ",|\"():") {
					t.Fatalf("SanitizeTerm left provider syntax in %q", cleaned)
				}
				for _, r := range cleaned {
					if r < 0x20 || r == 0x7f {
						t.Fatalf("SanitizeTerm left a control rune in %q", cleaned)
					}
				}
			}
		}

		doi := NormalizeDOI(term)
		if strings.TrimSpace(doi) != doi || strings.ToLower(doi) != doi {
			t.Fatalf("NormalizeDOI(%q) = %q, want trimmed lowercase", term, doi)
		}
		record := Record{Title: term, DOI: term, Year: &fromYear}
		key := record.Key()
		switch {
		case doi != "":
			if !strings.HasPrefix(key, "doi:") {
				t.Fatalf("Record.Key() = %q, want doi: prefix for DOI %q", key, doi)
			}
		case TitleKey(term) == "":
			if key != "" {
				t.Fatalf("Record.Key() = %q, want empty without DOI or title key", key)
			}
		}
	})
}

func FuzzSanitizeTerm(f *testing.F) {
	f.Add("weed, crop: UAV (test)")
	f.Add("a|b \"c\" (d)")
	f.Add("\t\n x \r y")
	f.Add("")

	f.Fuzz(func(t *testing.T, term string) {
		cleaned := SanitizeTerm(term)
		if strings.ContainsAny(cleaned, ",|\"():") {
			t.Fatalf("SanitizeTerm(%q) = %q, provider syntax survived", term, cleaned)
		}
		for _, r := range cleaned {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("SanitizeTerm(%q) = %q, control rune survived", term, cleaned)
			}
		}
		if cleaned != strings.TrimSpace(cleaned) || strings.Contains(cleaned, "  ") {
			t.Fatalf("SanitizeTerm(%q) = %q, want single-space fields", term, cleaned)
		}
		if again := SanitizeTerm(cleaned); again != cleaned {
			t.Fatalf("SanitizeTerm is not idempotent: %q -> %q -> %q", term, cleaned, again)
		}
		if utf8.RuneCountInString(cleaned) > utf8.RuneCountInString(term) {
			t.Fatalf("SanitizeTerm(%q) = %q grew the input", term, cleaned)
		}
	})
}

func FuzzTitleKey(f *testing.F) {
	f.Add("Multispectral weed segmentation")
	f.Add("雜草分割 UAV 2023!")
	f.Add("!!! ---")
	f.Add("")

	f.Fuzz(func(t *testing.T, title string) {
		key := TitleKey(title)
		for _, r := range key {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				t.Fatalf("TitleKey(%q) = %q, non letter/digit rune %q survived", title, key, r)
			}
		}
		if again := TitleKey(key); again != key {
			t.Fatalf("TitleKey is not idempotent: %q -> %q -> %q", title, key, again)
		}
		if utf8.RuneCountInString(key) > utf8.RuneCountInString(title) {
			t.Fatalf("TitleKey(%q) = %q grew the input", title, key)
		}
	})
}

func FuzzNormalizeDOI(f *testing.F) {
	f.Add("https://doi.org/10.1000/ABC")
	f.Add("doi:10.1000/abc")
	f.Add(" 10.1000/Xyz ")
	f.Add("http://dx.doi.org/10.1/A")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		doi := NormalizeDOI(raw)
		// Only trimmed-lowercase is a safe invariant: stripping runs the
		// prefix list once in order, so a layered prefix such as
		// "doi:https://doi.org/10..." legitimately survives one pass.
		if strings.TrimSpace(doi) != doi || strings.ToLower(doi) != doi {
			t.Fatalf("NormalizeDOI(%q) = %q, want trimmed lowercase", raw, doi)
		}
		// Rune (not byte) count: ToLower expands an invalid UTF-8 byte
		// to the 3-byte RuneError, so byte length can legitimately grow.
		if utf8.RuneCountInString(doi) > utf8.RuneCountInString(raw) {
			t.Fatalf("NormalizeDOI(%q) = %q grew the input", raw, doi)
		}
	})
}
