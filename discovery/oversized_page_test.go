package discovery

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// chunkProvider mimics the oversized-page shape that motivated issue #28:
// like Semantic Scholar's bulk endpoint it ignores the requested page size,
// returns a fixed-size chunk per call, and pages with an opaque token.
// Its corpus records are numbered 1..N in ProviderID and Title so tests
// can assert that accepted records form a hole-free prefix.
type chunkProvider struct {
	descriptor Descriptor
	corpus     []Record
	chunk      int

	mu        sync.Mutex
	calls     []Cursor
	pageSizes []int
}

func newChunkProvider(key string, total, chunk int) *chunkProvider {
	records := make([]Record, total)
	for i := range records {
		records[i] = Record{
			ProviderID: fmt.Sprintf("%s-%d", key, i+1),
			Title:      fmt.Sprintf("%s record %d", key, i+1),
		}
	}
	return &chunkProvider{
		descriptor: Descriptor{
			Key: key, Label: key, Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required",
			Capabilities: Capabilities{
				Search: true, CursorPaging: true,
				MaxPageSize: 1000, MaxRecords: 10000,
			},
		},
		corpus: records,
		chunk:  chunk,
	}
}

func (p *chunkProvider) Describe() Descriptor { return p.descriptor }

func (p *chunkProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}

func (p *chunkProvider) Fetch(_ context.Context, _ TranslatedQuery, cursor Cursor, pageSize int) (Batch, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, cursor)
	p.pageSizes = append(p.pageSizes, pageSize)
	start, _ := strconv.Atoi(cursor.Token)
	if start < 0 {
		start = 0
	}
	if start > len(p.corpus) {
		start = len(p.corpus)
	}
	end := start + p.chunk // pageSize deliberately ignored, like the S2 bulk chunk
	if end > len(p.corpus) {
		end = len(p.corpus)
	}
	records := append([]Record(nil), p.corpus[start:end]...)
	batch := Batch{Records: records, Total: intPointer(len(p.corpus))}
	if end < len(p.corpus) {
		batch.HasMore = true
		batch.Next = Cursor{Token: strconv.Itoa(end)}
	}
	return batch, nil
}

func (p *chunkProvider) fetchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// assertHoleFreePrefix checks that records are exactly prefix-1..prefix-k
// in order: no gaps where an oversized chunk was skipped.
func assertHoleFreePrefix(t *testing.T, records []Record, prefix string) {
	t.Helper()
	for i, record := range records {
		want := fmt.Sprintf("%s-%d", prefix, i+1)
		if record.ProviderID != want {
			t.Fatalf("records[%d] = %q, want %q (coverage hole): %+v", i, record.ProviderID, want, records)
		}
	}
}

func progressFetched(events []Progress) []int {
	fetched := make([]int, len(events))
	for i, event := range events {
		fetched[i] = event.Fetched
	}
	return fetched
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A 250-record chunk fetched at PageSize=100 must be drained from the leg
// buffer across serves (100/100/50) with a single Fetch call, leaving every
// record — including 101..250 — reachable.
func TestRunOversizedChunkIsBufferedWithinLegCap(t *testing.T) {
	provider := newChunkProvider("s2like", 250, 250)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 250, PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	var events []Progress
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		events = append(events, event)
	})
	if len(result.Records) != 250 || result.Legs[0].Fetched != 250 {
		t.Fatalf("accepted = %d (leg fetched %d), want 250", len(result.Records), result.Legs[0].Fetched)
	}
	assertHoleFreePrefix(t, result.Records, "s2like")
	if result.Legs[0].Status != LegComplete || result.Status != RunSucceeded {
		t.Fatalf("leg/run status = %q/%q, want complete/succeeded", result.Legs[0].Status, result.Status)
	}
	if got := provider.fetchCount(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1 (buffered excess must not refetch)", got)
	}
	if want := []int{100, 200, 250}; !equalInts(progressFetched(events), want) {
		t.Fatalf("progress Fetched = %v, want %v (serves of 100/100/50)", progressFetched(events), want)
	}
	for i, event := range events {
		if event.Event != ProgressPage || event.Provider != "s2like" {
			t.Fatalf("event %d = %#v, want a page event from s2like", i, event)
		}
	}
}

// The hole that #28 reported: with a run budget smaller than the chunk, the
// old engine accepted the first reservation's worth, advanced the cursor
// past the rest of the chunk, and accepted again from the next chunk. The
// buffered engine must accept a hole-free prefix of exactly TotalLimit
// records and stop capped once the budget is spent mid-buffer.
func TestRunOversizedChunkWithTotalLimitIsExactAndHoleFree(t *testing.T) {
	provider := newChunkProvider("s2like", 500, 250)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 500, PageSize: 100, TotalLimit: 150})
	if err != nil {
		t.Fatal(err)
	}
	var events []Progress
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		events = append(events, event)
	})
	if len(result.Records) != 150 || result.Legs[0].Fetched != 150 {
		t.Fatalf("accepted = %d (leg fetched %d), want exactly 150", len(result.Records), result.Legs[0].Fetched)
	}
	assertHoleFreePrefix(t, result.Records, "s2like")
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("leg/run status = %q/%q, want capped/partial", result.Legs[0].Status, result.Status)
	}
	if !result.BudgetExhausted {
		t.Fatalf("BudgetExhausted = false, want true: %+v", result)
	}
	found := false
	for _, note := range result.Legs[0].Notes {
		if strings.Contains(note, "run record budget exhausted; leg stopped") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing budget-exhaustion note: %+v", result.Legs[0].Notes)
	}
	if got := provider.fetchCount(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1 (budget ran out inside the first chunk's buffer)", got)
	}
	if want := []int{100, 150}; !equalInts(progressFetched(events), want) {
		t.Fatalf("progress Fetched = %v, want %v", progressFetched(events), want)
	}
}

// TotalLimit exactness with oversized chunks across concurrent legs: the
// split between legs is scheduling-dependent, the total is not, and each
// leg's accepted records must be a hole-free prefix of its own corpus
// because buffered excess is served before any cursor advance.
func TestRunOversizedChunksAcrossLegsKeepTotalLimitExact(t *testing.T) {
	alpha := newChunkProvider("alpha", 500, 250)
	beta := newChunkProvider("beta", 500, 250)
	engine := testEngine(alpha, beta)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 500, PageSize: 100, TotalLimit: 120})
	if err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 5; run++ {
		result := engine.Run(context.Background(), plan)
		if len(result.Records) != 120 {
			t.Fatalf("run %d: accepted = %d, want exactly 120", run, len(result.Records))
		}
		if !result.BudgetExhausted || result.Status != RunPartial {
			t.Fatalf("run %d: BudgetExhausted = %v, status = %q, want true/partial", run, result.BudgetExhausted, result.Status)
		}
		fetched := 0
		for _, leg := range result.Legs {
			fetched += leg.Fetched
			if leg.Status != LegCapped {
				t.Fatalf("run %d: leg %s status = %q, want capped", run, leg.Provider, leg.Status)
			}
		}
		if fetched != 120 {
			t.Fatalf("run %d: leg fetched total = %d, want 120", run, fetched)
		}
		for _, prefix := range []string{"alpha", "beta"} {
			var mine []Record
			for _, record := range result.Records {
				if strings.HasPrefix(record.ProviderID, prefix+"-") {
					mine = append(mine, record)
				}
			}
			assertHoleFreePrefix(t, mine, prefix)
		}
	}
}

// Reaching the leg cap inside a buffered chunk ends the leg capped (the
// provider still has more), with the accepted prefix intact.
func TestRunOversizedChunkStopsCappedAtLegCapMidBuffer(t *testing.T) {
	provider := newChunkProvider("s2like", 500, 250)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 120, PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	var events []Progress
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		events = append(events, event)
	})
	if len(result.Records) != 120 || result.Legs[0].Fetched != 120 {
		t.Fatalf("accepted = %d (leg fetched %d), want 120", len(result.Records), result.Legs[0].Fetched)
	}
	assertHoleFreePrefix(t, result.Records, "s2like")
	if result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("leg/run status = %q/%q, want capped/partial", result.Legs[0].Status, result.Status)
	}
	if got := provider.fetchCount(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
	if want := []int{100, 120}; !equalInts(progressFetched(events), want) {
		t.Fatalf("progress Fetched = %v, want %v", progressFetched(events), want)
	}
}

// Drop rules apply when records are served from the buffer, not when the
// batch arrives: blank-ID and repeated-ID records sitting in the buffered
// excess are dropped (with the usual notes), and the valid records behind
// them are still accepted.
func TestRunOversizedChunkAppliesDropRulesToBufferedRecords(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 100, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "r1", Title: "One"},
			{ProviderID: "r2", Title: "Two"},
			{ProviderID: "r3", Title: "Three"},
			{ProviderID: "", Title: "No identity"},
			{ProviderID: "r1", Title: "One repeated"},
			{ProviderID: "r4", Title: "Four"},
			{ProviderID: "r5", Title: "Five"},
		}, Total: intPointer(7)},
	)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 5 {
		t.Fatalf("accepted = %d, want 5 valid records: %+v", len(result.Records), result.Records)
	}
	for i, want := range []string{"r1", "r2", "r3", "r4", "r5"} {
		if result.Records[i].ProviderID != want {
			t.Fatalf("records[%d] = %q, want %q", i, result.Records[i].ProviderID, want)
		}
	}
	notes := strings.Join(result.Legs[0].Notes, "\n")
	if !strings.Contains(notes, "dropped a record without a stable provider identifier") {
		t.Fatalf("missing blank-ID drop note: %+v", result.Legs[0].Notes)
	}
	if !strings.Contains(notes, "dropped a repeated provider identifier within this source") {
		t.Fatalf("missing duplicate drop note: %+v", result.Legs[0].Notes)
	}
	if result.Legs[0].Status != LegComplete {
		t.Fatalf("leg status = %q, want complete", result.Legs[0].Status)
	}
}

// Interaction of #28 buffering with #26 no-progress termination: a single
// oversized batch whose first three serves accept nothing (all blank IDs)
// must NOT trip the no-progress cap — progress is judged per fetched
// batch, and this batch still yields records behind the dropped ones.
func TestRunOversizedBatchSparseDropsDoNotTripNoProgress(t *testing.T) {
	provider := newChunkProvider("sparse", 350, 350)
	for i := range provider.corpus[:300] {
		provider.corpus[i].ProviderID = ""
	}
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 100, PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 50 || result.Legs[0].Fetched != 50 {
		t.Fatalf("accepted = %d (leg fetched %d), want 50: %+v", len(result.Records), result.Legs[0].Fetched, result.Legs[0].Notes)
	}
	if result.Legs[0].Status != LegComplete {
		t.Fatalf("leg status = %q, want complete (per-batch progress accounting)", result.Legs[0].Status)
	}
	if got := provider.fetchCount(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
}
