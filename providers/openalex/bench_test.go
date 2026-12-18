// Benchmark for OpenAlex abstract rebuild. Run manually, e.g.:
//
//	go test ./providers/openalex/ -run '^$' -bench . -benchmem
package openalex

import (
	"fmt"
	"testing"
)

var benchSinkString string

func BenchmarkRebuildAbstract(b *testing.B) {
	// Benign fixture-shaped index: 20 words at consecutive positions.
	index := make(map[string][]int, 20)
	for i := range 20 {
		index[fmt.Sprintf("word%d", i)] = []int{i}
	}
	b.ReportAllocs()
	for range b.N {
		benchSinkString = rebuildAbstract(index)
	}
}
