package discovery

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRunSanitizesOversizedMessyRecordMetadata(t *testing.T) {
	// Sorted provider order after trimming: p-0empty (no usable values),
	// p-a, p-b, p-c, p-d are kept; p-e and p-f exceed the provider bound.
	// Inside p-a, a-empty is dropped without consuming a field slot, then
	// k01..k08 are kept and k09/k10 exceed the per-provider bound.
	longValue := strings.Repeat("é", 250)
	innerA := map[string]string{
		"":        "dropped: empty key",
		"   ":     "dropped: blank key",
		"a-empty": " \t\n ",
		"k01":     "  many \n\t spaces   here ",
		"k02":     longValue,
		"k03":     "v3",
		" k04 ":   "v4",
		"k05":     "v5",
		"k06":     "v6",
		"k07":     "v7",
		"k08":     "v8",
		"k09":     "excess",
		"k10":     "excess",
		"k03 ":    "duplicate after trimming",
	}
	metadata := map[string]map[string]string{
		"p-0empty": {"only": "   "},
		"p-a":      innerA,
		"p-a ":     {"other": "duplicate provider after trimming"},
		"p-b":      {"field": "b"},
		"p-c":      {"field": "c"},
		"p-d":      {"field": "d"},
		"p-e":      {"field": "e"},
		"p-f":      {"field": "f"},
		"  ":       {"field": "dropped: blank provider key"},
	}
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "1", Title: "Messy metadata", Metadata: metadata},
		}, Total: intPointer(1)},
	)
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if result.Status != RunSucceeded || result.Legs[0].Status != LegComplete || len(result.Records) != 1 {
		t.Fatalf("oversized metadata failed or lost the record: %+v", result)
	}
	if len(result.Legs[0].Notes) != 0 {
		t.Fatalf("sanitization added unexpected leg notes: %+v", result.Legs[0].Notes)
	}
	record := result.Records[0]
	if len(record.Metadata) != maxMetadataProviders {
		t.Fatalf("providers = %d, want %d: %+v", len(record.Metadata), maxMetadataProviders, record.Metadata)
	}
	for _, dropped := range []string{"p-e", "p-f", "p-0empty", ""} {
		if _, ok := record.Metadata[dropped]; ok {
			t.Fatalf("provider %q should have been dropped: %+v", dropped, record.Metadata)
		}
	}
	pa, ok := record.Metadata["p-a"]
	if !ok {
		t.Fatalf("trimmed provider key p-a missing: %+v", record.Metadata)
	}
	if len(pa) != maxMetadataKeysPerProvider {
		t.Fatalf("p-a fields = %d, want %d: %+v", len(pa), maxMetadataKeysPerProvider, pa)
	}
	for _, dropped := range []string{"a-empty", "k09", "k10", ""} {
		if _, ok := pa[dropped]; ok {
			t.Fatalf("field %q should have been dropped: %+v", dropped, pa)
		}
	}
	if pa["k01"] != "many spaces here" {
		t.Fatalf("k01 = %q, whitespace was not collapsed", pa["k01"])
	}
	if pa["k03"] != "v3" {
		t.Fatalf("k03 = %q, want the deterministically first trimmed value v3", pa["k03"])
	}
	if got := utf8.RuneCountInString(pa["k02"]); got != maxMetadataValueRunes {
		t.Fatalf("k02 runes = %d, want %d (value truncated): %q...", got, maxMetadataValueRunes, pa["k02"])
	}
	if record.Metadata["p-b"]["field"] != "b" || record.Metadata["p-c"]["field"] != "c" || record.Metadata["p-d"]["field"] != "d" {
		t.Fatalf("kept providers lost values: %+v", record.Metadata)
	}
	// Sanitization builds a new map; the adapter's original is untouched.
	if _, ok := provider.batches[0].Records[0].Metadata["p-a "]; !ok {
		t.Fatalf("adapter metadata was mutated in place: %+v", provider.batches[0].Records[0].Metadata)
	}
}

func TestSanitizeMetadataLeavesEmptyResultNil(t *testing.T) {
	if got := sanitizeMetadata(nil); got != nil {
		t.Fatalf("nil input sanitized to %+v", got)
	}
	messy := map[string]map[string]string{
		" ":     {"k": "v"},
		"alpha": {" ": "v", "k": "  \n "},
	}
	if got := sanitizeMetadata(messy); got != nil {
		t.Fatalf("all-unusable input sanitized to %+v, want nil", got)
	}
}

func TestRecordMetadataJSONOmittedWhenEmptyAndRoundTrips(t *testing.T) {
	without := Record{Provider: "open", ProviderID: "1", Title: "Plain"}
	raw, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"metadata"`) {
		t.Fatalf("empty metadata was marshaled: %s", raw)
	}

	with := Record{
		Provider:   "biorxiv",
		ProviderID: "10.1101/x",
		Title:      "With metadata",
		Metadata:   map[string]map[string]string{"biorxiv": {"license": "cc_by", "published_doi": "10.1234/pub"}},
	}
	raw, err = json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"metadata":{"biorxiv":{"license":"cc_by","published_doi":"10.1234/pub"}}`) {
		t.Fatalf("populated metadata missing or misshaped: %s", raw)
	}
	var decoded Record
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Metadata, with.Metadata) {
		t.Fatalf("round-trip metadata = %+v, want %+v", decoded.Metadata, with.Metadata)
	}
	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(raw) {
		t.Fatalf("round-trip JSON unstable:\n%s\n%s", raw, again)
	}
}
