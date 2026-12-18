package biorxiv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func metadataEntryFixture(published, license string) string {
	return fmt.Sprintf(
		`{"doi":"10.1101/2024.01.02.123456","title":"Weed segmentation from UAV imagery","authors":"Ada Rossi; Bo Chen","date":"2024-01-02","version":"2","category":"plant biology","abstract":"Multispectral mapping.","published":%q,"license":%q}`,
		published, license)
}

func fetchSingleEntry(t *testing.T, entry string) discovery.Record {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(envelopeFixture(1, 0, entry)))
	}))
	defer server.Close()

	provider := New(Config{Enabled: true, BaseURL: server.URL})
	translated, err := provider.Translate(discovery.Query{
		Concepts: []discovery.Concept{{Terms: []string{"weed"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := provider.Fetch(context.Background(), translated, discovery.Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 1 {
		t.Fatalf("records = %d, want 1: %+v", len(batch.Records), batch)
	}
	return batch.Records[0]
}

func TestFetchPopulatesPublishedDOIAndLicenseMetadata(t *testing.T) {
	record := fetchSingleEntry(t, metadataEntryFixture(
		" https://doi.org/10.1234/Published.DOI ",
		"  cc_by   4.0\n",
	))
	want := map[string]map[string]string{
		Key: {
			"published_doi": "10.1234/published.doi",
			"license":       "cc_by 4.0",
		},
	}
	if !reflect.DeepEqual(record.Metadata, want) {
		t.Fatalf("metadata = %+v, want %+v", record.Metadata, want)
	}
	// Existing normalized fields are unchanged by the metadata addition.
	if record.Venue != "bioRxiv plant biology" || record.Type != "preprint" ||
		record.DOI != "10.1101/2024.01.02.123456" || record.ProviderID != record.DOI {
		t.Fatalf("normalized record changed: %+v", record)
	}
}

func TestFetchOmitsMetadataWhenPublishedAndLicenseAbsent(t *testing.T) {
	cases := []struct {
		name  string
		entry string
	}{
		{
			name:  "empty and NA sentinel values",
			entry: metadataEntryFixture("NA", "  "),
		},
		{
			name:  "blank published and NA license",
			entry: metadataEntryFixture("", "NA"),
		},
		{
			name: "fields missing upstream",
			entry: `{"doi":"10.1101/2024.01.02.123456","title":"Weed segmentation from UAV imagery",` +
				`"authors":"Ada Rossi","date":"2024-01-02","version":"1","category":"plant biology","abstract":""}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := fetchSingleEntry(t, tc.entry)
			if record.Metadata != nil {
				t.Fatalf("metadata = %+v, want nil when published/license are absent", record.Metadata)
			}
		})
	}
}
