package discovery

import (
	"context"
	"testing"
)

func TestRunUsesLegSourceAndOwnsDuplicateHints(t *testing.T) {
	p := testProvider("alpha", Capabilities{MaxPageSize: 10, MaxRecords: 100}, Batch{Records: []Record{
		{Provider: "other", ProviderID: "one", Title: "Shared", Duplicate: true, DuplicateOf: "other:x"},
		{Provider: "alpha", ProviderID: "one", Title: "Replay"},
		{ProviderID: "two", Title: "Shared"},
	}})
	engine := testEngine(p)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 2 || result.DuplicateCount != 1 || !noProgressNoteContains(result, "conflicting record provider") {
		t.Fatalf("unexpected result %+v", result)
	}
	first, second := result.Records[0], result.Records[1]
	if first.Provider != "alpha" || first.Duplicate || first.DuplicateOf != "" || second.Provider != "alpha" || !second.Duplicate || second.DuplicateOf != "alpha:one" {
		t.Fatalf("records %+v", result.Records)
	}
}
