// Benchmarks for discovery hot paths. Run manually, e.g.:
//
//	go test ./discovery/ -run '^$' -bench . -benchmem
package discovery

import (
	"strings"
	"testing"
)

var (
	benchSinkString   string
	benchSinkMetadata map[string]map[string]string
)

func BenchmarkTitleKey(b *testing.B) {
	title := "Multispectral weed segmentation with UAV imagery improves accuracy in field trials 2023"
	b.ReportAllocs()
	for range b.N {
		benchSinkString = TitleKey(title)
	}
}

func BenchmarkRecordKey(b *testing.B) {
	year := 2023
	record := Record{
		Provider: "openalex", ProviderID: "W123",
		Title: "Multispectral weed segmentation with UAV imagery", Year: &year,
	}
	b.ReportAllocs()
	for range b.N {
		benchSinkString = record.Key()
	}
}

func BenchmarkPlanComputedDigest(b *testing.B) {
	query := testQuery()
	plan := Plan{
		Purpose:   PurposeHarvest,
		Query:     query,
		QueryText: query.Boolean(),
		Legs: []PlannedLeg{{
			Provider: "openalex", Label: "OpenAlex", Cap: 200, CapSource: "request", PageSize: 100,
			Translated: TranslatedQuery{
				Provider: "openalex", Query: query.Boolean(),
				Params: []Param{{Name: "filter", Value: "title_and_abstract.search:uav"}},
			},
		}},
		TotalLimit: 200,
	}
	b.ReportAllocs()
	for range b.N {
		benchSinkString = plan.ComputedDigest()
	}
}

func BenchmarkSanitizeMetadata(b *testing.B) {
	metadata := map[string]map[string]string{
		"biorxiv": {
			"license":       "cc_by",
			"published_doi": "10.1101/2023.01.01.000001",
			"note":          "  many \n\t spaces   " + strings.Repeat("é", 250) + "  ",
		},
		"openalex": {"primary_topic": "weed segmentation"},
	}
	b.ReportAllocs()
	for range b.N {
		benchSinkMetadata = sanitizeMetadata(metadata)
	}
}
