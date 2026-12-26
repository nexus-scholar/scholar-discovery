package discovery

import (
	"context"
	"strings"
	"testing"
)

func runNoProgressScript(t *testing.T, provider *scriptedProvider, limit, pageSize, totalLimit int) Result {
	t.Helper()
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{
		Purpose: PurposeHarvest, Query: testQuery(),
		Limit: limit, PageSize: pageSize, TotalLimit: totalLimit,
	})
	if err != nil {
		t.Fatal(err)
	}
	return engine.Run(context.Background(), plan)
}

func noProgressNoteContains(result Result, note string) bool {
	for _, candidate := range result.Legs[0].Notes {
		if strings.Contains(candidate, note) {
			return true
		}
	}
	return false
}

func TestRunLegStopsOnCursorCycleABToA(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}}, HasMore: true, Next: Cursor{Token: "a"}},
		Batch{Records: []Record{{ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Token: "b"}},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}, HasMore: true, Next: Cursor{Token: "a"}},
		Batch{Records: []Record{{ProviderID: "4", Title: "Four"}}, HasMore: true, Next: Cursor{Token: "b"}},
	)
	result := runNoProgressScript(t, provider, 10, 10, 0)
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("cycle leg status = %q (run %q), want capped/partial: %+v", result.Legs[0].Status, result.Status, result)
	}
	if result.Legs[0].Fetched != 3 {
		t.Fatalf("fetched = %d, want 3 accepted before the cycle back to a", result.Legs[0].Fetched)
	}
	if len(provider.calls) != 3 {
		t.Fatalf("fetch calls = %d, want 3 (initial, a, b) before the cycle is detected: %v", len(provider.calls), provider.calls)
	}
	if provider.calls[1] != (Cursor{Token: "a"}) || provider.calls[2] != (Cursor{Token: "b"}) {
		t.Fatalf("request cursors = %v, want initial then a then b", provider.calls)
	}
	if !noProgressNoteContains(result, "cursor already seen in this leg") {
		t.Fatalf("notes = %v, want a seen-cursor cycle note", result.Legs[0].Notes)
	}
}

func TestRunLegStopsOnCursorCycleWithLongTokens(t *testing.T) {
	longA := strings.Repeat("a", 5000)
	longB := strings.Repeat("b", 5000)
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}}, HasMore: true, Next: Cursor{Token: longA}},
		Batch{Records: []Record{{ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Token: longB}},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}, HasMore: true, Next: Cursor{Token: longA}},
	)
	result := runNoProgressScript(t, provider, 10, 10, 0)
	if result.Legs[0].Status != LegCapped || !noProgressNoteContains(result, "cursor already seen in this leg") {
		t.Fatalf("long-token cycle not detected: %+v", result.Legs[0])
	}
	if cursorKeyOf(Cursor{Token: longA}) == cursorKeyOf(Cursor{Token: longB}) {
		t.Fatal("distinct long tokens hashed to the same cursor key")
	}
}

func TestRunLegStopsOnDistinctCursorsReplayingRecords(t *testing.T) {
	batches := make([]Batch, 6)
	for i := range batches {
		batches[i] = Batch{
			Records: []Record{
				{ProviderID: "1", Title: "One"},
				{ProviderID: "2", Title: "Two"},
			},
			HasMore: true, Next: Cursor{Offset: (i + 1) * 10},
		}
	}
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100}, batches...)
	// TotalLimit is set so a reservation leak on a zero-accepted exit would
	// surface as a budget-exhaustion stop instead of the progress stop.
	result := runNoProgressScript(t, provider, 10, 2, 4)
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("replay leg status = %q (run %q), want capped/partial: %+v", result.Legs[0].Status, result.Status, result)
	}
	if result.Legs[0].Fetched != 2 || len(result.Records) != 2 {
		t.Fatalf("fetched = %d records = %d, want the first page only", result.Legs[0].Fetched, len(result.Records))
	}
	if len(provider.calls) != 4 {
		t.Fatalf("fetch calls = %d, want 1 accepting page + 3 replay pages", len(provider.calls))
	}
	if !noProgressNoteContains(result, "no accepted progress for 3 consecutive pages") {
		t.Fatalf("notes = %v, want a no-progress note", result.Legs[0].Notes)
	}
	if result.BudgetExhausted || noProgressNoteContains(result, "run record budget exhausted") {
		t.Fatalf("zero-progress stop mislabeled as budget exhaustion (reservation leak?): %+v", result)
	}
}

func TestRunLegStopsOnAllMissingIdentifierPages(t *testing.T) {
	missing := Batch{
		Records: []Record{{Title: "No identity"}, {Title: "Also none"}},
		HasMore: true,
	}
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: missing.Records, HasMore: true, Next: Cursor{Offset: 2}},
		Batch{Records: missing.Records, HasMore: true, Next: Cursor{Offset: 4}},
		Batch{Records: missing.Records, HasMore: true, Next: Cursor{Offset: 6}},
		Batch{Records: missing.Records, HasMore: true, Next: Cursor{Offset: 8}},
	)
	result := runNoProgressScript(t, provider, 10, 2, 0)
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("missing-ID leg status = %q (run %q), want capped/partial: %+v", result.Legs[0].Status, result.Status, result)
	}
	if result.Legs[0].Fetched != 0 || len(provider.calls) != 3 {
		t.Fatalf("fetched = %d calls = %d, want 0 accepted and a stop after 3 pages", result.Legs[0].Fetched, len(provider.calls))
	}
	if !noProgressNoteContains(result, "no accepted progress for 3 consecutive pages") {
		t.Fatalf("notes = %v, want a no-progress note", result.Legs[0].Notes)
	}
	if !noProgressNoteContains(result, "dropped a record without a stable provider identifier") {
		t.Fatalf("notes = %v, want the dropped-record note", result.Legs[0].Notes)
	}
}

func TestRunLegStopsOnAllDuplicatePages(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 10}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One again"}, {ProviderID: "2", Title: "Two again"}}, HasMore: true, Next: Cursor{Offset: 20}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One yet again"}, {ProviderID: "2", Title: "Two yet again"}}, HasMore: true, Next: Cursor{Offset: 30}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One once more"}, {ProviderID: "2", Title: "Two once more"}}, HasMore: true, Next: Cursor{Offset: 40}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One forever"}, {ProviderID: "2", Title: "Two forever"}}, HasMore: true, Next: Cursor{Offset: 50}},
	)
	result := runNoProgressScript(t, provider, 10, 2, 0)
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("duplicate leg status = %q (run %q), want capped/partial: %+v", result.Legs[0].Status, result.Status, result)
	}
	if result.Legs[0].Fetched != 2 || len(provider.calls) != 4 {
		t.Fatalf("fetched = %d calls = %d, want 2 accepted and a stop after 3 duplicate pages", result.Legs[0].Fetched, len(provider.calls))
	}
	if !noProgressNoteContains(result, "no accepted progress for 3 consecutive pages") {
		t.Fatalf("notes = %v, want a no-progress note", result.Legs[0].Notes)
	}
	if !noProgressNoteContains(result, "dropped a repeated provider identifier within this source") {
		t.Fatalf("notes = %v, want the repeated-record note", result.Legs[0].Notes)
	}
}

func TestRunLegSparseZeroPagesBelowThresholdStillCompletes(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{Title: "No identity"}}, HasMore: true, Next: Cursor{Offset: 10}},
		Batch{Records: []Record{{Title: "Still none"}}, HasMore: true, Next: Cursor{Offset: 20}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 30}},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}},
	)
	result := runNoProgressScript(t, provider, 10, 10, 0)
	if result.Legs[0].Status != LegComplete || result.Status != RunSucceeded {
		t.Fatalf("sparse leg status = %q (run %q), want complete/succeeded: %+v", result.Legs[0].Status, result.Status, result)
	}
	if result.Legs[0].Fetched != 3 || len(provider.calls) != 4 {
		t.Fatalf("fetched = %d calls = %d, want 3 accepted over 4 pages", result.Legs[0].Fetched, len(provider.calls))
	}
	if noProgressNoteContains(result, "no accepted progress") {
		t.Fatalf("notes = %v, want no no-progress stop below the threshold", result.Legs[0].Notes)
	}
}

func TestRunLegResetsZeroProgressAfterAcceptedPage(t *testing.T) {
	// Two zero pages, one accepted, two zero pages, one accepted reaching
	// the cap: 6 pages for a cap of 2, the densest legitimate pattern the
	// zero-progress threshold allows. The absolute page bound (9 here)
	// must not pre-empt the cap stop.
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{Title: "No identity"}}, HasMore: true, Next: Cursor{Offset: 10}},
		Batch{Records: []Record{{Title: "Still none"}}, HasMore: true, Next: Cursor{Offset: 20}},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}}, HasMore: true, Next: Cursor{Offset: 30}},
		Batch{Records: []Record{{Title: "None again"}}, HasMore: true, Next: Cursor{Offset: 40}},
		Batch{Records: []Record{{Title: "None still"}}, HasMore: true, Next: Cursor{Offset: 50}},
		Batch{Records: []Record{{ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 60}},
	)
	result := runNoProgressScript(t, provider, 2, 10, 0)
	if result.Legs[0].Status != LegCapped || result.Legs[0].Fetched != 2 {
		t.Fatalf("leg status = %q fetched = %d, want capped at the cap of 2: %+v", result.Legs[0].Status, result.Legs[0].Fetched, result)
	}
	if len(provider.calls) != 6 {
		t.Fatalf("fetch calls = %d, want 6 for the densest legitimate pattern", len(provider.calls))
	}
	if noProgressNoteContains(result, "no accepted progress") {
		t.Fatalf("notes = %v, want the zero counter reset by the accepted page", result.Legs[0].Notes)
	}
	if noProgressNoteContains(result, "maximum pages for its cap") {
		t.Fatalf("notes = %v, want no absolute-bound stop on a legitimate pattern", result.Legs[0].Notes)
	}
}

func TestRunLegNormalPagingStillCompletes(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 2}},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}, {ProviderID: "4", Title: "Four"}}, HasMore: true, Next: Cursor{Offset: 4}},
		Batch{Records: []Record{{ProviderID: "5", Title: "Five"}}},
	)
	result := runNoProgressScript(t, provider, 10, 2, 0)
	if result.Legs[0].Status != LegComplete || result.Status != RunSucceeded || result.Legs[0].Fetched != 5 {
		t.Fatalf("normal leg = %+v run %q, want complete with 5 fetched", result.Legs[0], result.Status)
	}
	if len(provider.calls) != 3 || provider.calls[1] != (Cursor{Offset: 2}) || provider.calls[2] != (Cursor{Offset: 4}) {
		t.Fatalf("request cursors = %v, want monotonic offsets 0, 2, 4", provider.calls)
	}
}

func TestRunLegImmediateCursorRepeatKeepsExistingNote(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}}, HasMore: true, Next: Cursor{Token: "a"}},
		Batch{Records: []Record{{ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Token: "a"}},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}, HasMore: true, Next: Cursor{Token: "b"}},
	)
	result := runNoProgressScript(t, provider, 10, 10, 0)
	if result.Legs[0].Status != LegCapped || len(provider.calls) != 2 || result.Legs[0].Fetched != 2 {
		t.Fatalf("immediate-repeat leg = %+v calls = %d, want capped after 2 calls with 2 fetched", result.Legs[0], len(provider.calls))
	}
	if !noProgressNoteContains(result, "provider returned a repeated page cursor; paging stopped before coverage was exhausted") {
		t.Fatalf("notes = %v, want the pre-existing immediate-repeat note", result.Legs[0].Notes)
	}
	if noProgressNoteContains(result, "cursor already seen in this leg") {
		t.Fatalf("notes = %v, want the immediate-repeat branch to keep precedence", result.Legs[0].Notes)
	}
}

func TestMaxPagesPerLegBound(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	cases := []struct {
		cap  int
		want int
	}{
		{cap: 0, want: 6},
		{cap: -5, want: 6},
		{cap: 1, want: 6},
		{cap: 10, want: 33},
		{cap: 1_000_000, want: 3_000_003},
		{cap: maxInt, want: maxInt},
	}
	for _, tc := range cases {
		if got := maxPagesPerLeg(tc.cap); got != tc.want {
			t.Fatalf("maxPagesPerLeg(%d) = %d, want %d", tc.cap, got, tc.want)
		}
	}
}
