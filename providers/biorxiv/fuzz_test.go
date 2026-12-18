// Fuzz target for the bioRxiv flexible-number decoder.
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./providers/biorxiv/ -run '^$' -fuzz FuzzFlexInt -fuzztime 30s
package biorxiv

import (
	"testing"
)

func FuzzFlexInt(f *testing.F) {
	f.Add([]byte(`42`))
	f.Add([]byte(`"42"`))
	f.Add([]byte(`"NA"`))
	f.Add([]byte(`null`))
	f.Add([]byte(`-7`))
	f.Add([]byte(`"  12 "`))
	f.Add([]byte(`"not-a-number"`))
	f.Add([]byte(`1.5`))
	f.Add([]byte(``))
	f.Add([]byte(`"9999999999999999999999999"`))
	f.Add([]byte(`{"messages":[{"cursor":"3","count":2,"total":"10"}]}`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		var value flexInt
		err := value.UnmarshalJSON(raw)
		if err != nil && value.set {
			t.Fatalf("flexInt.UnmarshalJSON(%q) failed (%v) but marked the value set", raw, err)
		}
	})
}
