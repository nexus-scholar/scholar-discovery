// Fuzz target for the Semantic Scholar total-count decoder.
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./providers/semanticscholar/ -run '^$' -fuzz FuzzTotalCount -fuzztime 30s
package semanticscholar

import (
	"testing"
)

func FuzzTotalCount(f *testing.F) {
	f.Add([]byte(`42`))
	f.Add([]byte(`"42"`))
	f.Add([]byte(`null`))
	f.Add([]byte(`""`))
	f.Add([]byte(`"x"`))
	f.Add([]byte(`9999999999999999999999999`))
	f.Add([]byte(`-3`))
	f.Add([]byte(` 7 `))
	f.Add([]byte(`"42`))
	f.Add([]byte(``))
	f.Add([]byte(`{"total":42,"token":"s2-token-2","data":[]}`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		var value totalCount
		err := value.UnmarshalJSON(raw)
		if err != nil && value.Set {
			t.Fatalf("totalCount.UnmarshalJSON(%q) failed (%v) but marked the value set", raw, err)
		}
	})
}
