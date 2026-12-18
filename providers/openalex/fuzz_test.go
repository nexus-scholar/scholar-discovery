// Fuzz target for the OpenAlex inverted-index abstract rebuild, which
// parses provider-controlled positions.
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./providers/openalex/ -run '^$' -fuzz FuzzRebuildAbstract -fuzztime 30s
//
// KNOWN P0-1 (docs/PRODUCTION-AUDIT-2026-12.md): on the audited tree
// rebuildAbstract sizes its slice by the largest provider position, so a
// ~1e9 position forces a huge allocation. Seeds here are therefore benign
// only until the parallel fix lands; do not add a huge-position seed, or
// plain `go test` would hang/OOM pre-fix. Positions are otherwise passed
// through unclamped on purpose, so manual fuzzing can find a regression,
// and the length invariant below is the bound the fix must satisfy.
package openalex

import (
	"testing"
)

func FuzzRebuildAbstract(f *testing.F) {
	// Benign seeds from the works fixture shape: positions 0..3.
	f.Add("Weed", 0, "segmentation", 1, "with", 2, "UAVs", 3)
	f.Add("", 0, "", 1, "", 2, "", 3)
	f.Add("a", -1, "b", 0, "c", -5, "d", 2)
	f.Add("a", 0, "b", 5, "c", 10, "d", 15)

	f.Fuzz(func(t *testing.T, w0 string, p0 int, w1 string, p1 int, w2 string, p2 int, w3 string, p3 int) {
		words := []string{w0, w1, w2, w3}
		for i, word := range words {
			if len(word) > 24 {
				words[i] = word[:24]
			}
		}
		index := map[string][]int{
			words[0]: {p0},
			words[1]: {p1},
			words[2]: {p2},
			words[3]: {p3},
		}
		wordBytes, positions := 0, 0
		for word, pos := range index {
			wordBytes += len(word)
			positions += len(pos)
		}
		out := rebuildAbstract(index)
		// Sane bound: a generous multiple of the input size plus a floor
		// for small inputs / a fix that truncates to an absolute cap.
		// A position-driven allocation (the P0) blows far past this.
		bound := 16*(wordBytes+positions+16) + 16384
		if len(out) > bound {
			t.Fatalf("rebuildAbstract(%v) = %d bytes, exceeds bound %d", index, len(out), bound)
		}
	})
}
