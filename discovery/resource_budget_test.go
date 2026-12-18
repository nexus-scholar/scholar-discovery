package discovery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// gatedProvider blocks its first Fetch on gate (or ctx.Done) so tests can
// hold a budget reservation outstanding deterministically, then serves
// scripted batches like scriptedProvider.
type gatedProvider struct {
	descriptor Descriptor
	batches    []Batch
	gate       <-chan struct{}

	entered   chan struct{}
	enterOnce sync.Once
	mu        sync.Mutex
	calls     []Cursor
}

func newGatedProvider(key string, gate <-chan struct{}, batches ...Batch) *gatedProvider {
	return &gatedProvider{
		descriptor: Descriptor{
			Key: key, Label: key, Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 100, MaxRecords: 10000},
		},
		batches: batches,
		gate:    gate,
		entered: make(chan struct{}),
	}
}

func (p *gatedProvider) Describe() Descriptor { return p.descriptor }

func (p *gatedProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}

func (p *gatedProvider) Fetch(ctx context.Context, _ TranslatedQuery, cursor Cursor, _ int) (Batch, error) {
	p.enterOnce.Do(func() { close(p.entered) })
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	index := len(p.calls)
	p.calls = append(p.calls, cursor)
	if index >= len(p.batches) {
		return Batch{Total: intPointer(0)}, nil
	}
	return p.batches[index], nil
}

// blockingProvider blocks in Fetch until the context ends, so engine-bound
// and caller-cancellation tests never depend on sleeps.
type blockingProvider struct {
	descriptor Descriptor
	entered    chan struct{}
	enterOnce  sync.Once
}

func newBlockingProvider(key string) *blockingProvider {
	return &blockingProvider{
		descriptor: Descriptor{
			Key: key, Label: key, Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 100, MaxRecords: 10000},
		},
		entered: make(chan struct{}),
	}
}

func (p *blockingProvider) Describe() Descriptor { return p.descriptor }

func (p *blockingProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}

func (p *blockingProvider) Fetch(ctx context.Context, _ TranslatedQuery, _ Cursor, _ int) (Batch, error) {
	p.enterOnce.Do(func() { close(p.entered) })
	<-ctx.Done()
	return Batch{}, ctx.Err()
}

func startRun(engine *Engine, ctx context.Context, plan Plan) <-chan Result {
	results := make(chan Result, 1)
	go func() { results <- engine.Run(ctx, plan) }()
	return results
}

func awaitResult(t *testing.T, results <-chan Result) Result {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return")
		return Result{}
	}
}

func countNote(notes []string, note string) int {
	count := 0
	for _, candidate := range notes {
		if candidate == note {
			count++
		}
	}
	return count
}

func hasNoteFragment(notes []string, fragment string) bool {
	for _, note := range notes {
		if strings.Contains(note, fragment) {
			return true
		}
	}
	return false
}

// A leg whose reserve lands on a transient zero (every slot in-flight in
// another leg's fetch) must wait for the in-flight leg to settle its unused
// slots and then proceed — not die capped and latch BudgetExhausted while
// plenty of budget remains uncommitted.
func TestRunBudgetWaitsForReleaseInsteadOfDyingOnTransientZero(t *testing.T) {
	gate := make(chan struct{})
	alpha := newGatedProvider("alpha", gate,
		Batch{Records: []Record{{ProviderID: "a1", Title: "Alpha one"}}, Total: intPointer(1)})
	beta := newGatedProvider("beta", nil,
		Batch{Records: []Record{
			{ProviderID: "b1", Title: "Beta one"},
			{ProviderID: "b2", Title: "Beta two"},
		}, Total: intPointer(2)})
	engine := testEngine(alpha, beta)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2, TotalLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	results := startRun(engine, context.Background(), plan)
	// Alpha now holds a 2-slot reservation in-flight. Beta can take at most
	// the last slot for its first serve and must wait for alpha's unused
	// slot before serving its buffered second record.
	select {
	case <-alpha.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("alpha fetch never started")
	}
	close(gate)
	result := awaitResult(t, results)
	if len(result.Records) != 3 {
		t.Fatalf("accepted = %d, want 3 (waiting leg must proceed after release): %+v", len(result.Records), result)
	}
	for _, leg := range result.Legs {
		if leg.Status != LegComplete {
			t.Fatalf("leg %s status = %q, want complete (transient zero must not kill it)", leg.Provider, leg.Status)
		}
		if hasNoteFragment(leg.Notes, "run record budget exhausted") {
			t.Fatalf("leg %s mislabeled a transient zero as exhaustion: %+v", leg.Provider, leg.Notes)
		}
	}
	if result.Status != RunSucceeded || result.BudgetExhausted {
		t.Fatalf("run status/exhausted = %q/%v, want succeeded/false", result.Status, result.BudgetExhausted)
	}
}

// When every leg finishes naturally exactly as the committed count reaches
// TotalLimit, no leg wanted more than the budget allowed, so
// BudgetExhausted is false even though committed == TotalLimit.
func TestRunBudgetExhaustedFalseWhenRunCompletesExactlyAtCap(t *testing.T) {
	fake := NewFake(budgetRecords("exact", 4)...)
	engine := testEngine(fake)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2, TotalLimit: 4})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 4 || result.Legs[0].Status != LegComplete || result.Status != RunSucceeded {
		t.Fatalf("run = %+v, want 4 records, complete leg, succeeded run", result)
	}
	if result.BudgetExhausted {
		t.Fatalf("BudgetExhausted = true for a run that ended naturally at the cap: %+v", result)
	}
}

// The complementary branch: committed reaches TotalLimit while a leg still
// wants another page, so that leg stops because of the cap and the flag is
// true.
func TestRunBudgetExhaustedTrueWhenLegWantedMore(t *testing.T) {
	fake := NewFake(budgetRecords("over", 10)...)
	engine := testEngine(fake)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2, TotalLimit: 4})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 4 || result.Legs[0].Status != LegCapped || result.Status != RunPartial {
		t.Fatalf("run = %+v, want 4 records, capped leg, partial run", result)
	}
	if !result.BudgetExhausted {
		t.Fatalf("BudgetExhausted = false, want true when a leg was stopped by the spent cap: %+v", result)
	}
	if countNote(result.Legs[0].Notes, "run record budget exhausted; leg stopped") != 1 {
		t.Fatalf("notes = %+v, want exactly one budget-exhaustion note", result.Legs[0].Notes)
	}
}

// Exactness under the waiting reserve across concurrent legs: waiting legs
// retry after each settle, the total never exceeds (or undershoots) the
// cap while providers still have records, and the invariant
// remaining+outstanding+committed == total is restored at run end.
func TestRunConcurrentLegsExactTotalWithWaitingReserve(t *testing.T) {
	alpha := NewFake(budgetRecords("alpha", 100)...)
	alpha.Key = "alpha"
	beta := NewFake(budgetRecords("beta", 100)...)
	beta.Key = "beta"
	gamma := NewFake(budgetRecords("gamma", 100)...)
	gamma.Key = "gamma"
	engine := testEngine(alpha, beta, gamma)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 100, PageSize: 3, TotalLimit: 37})
	if err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 5; run++ {
		result := engine.Run(context.Background(), plan)
		if len(result.Records) != 37 {
			t.Fatalf("run %d: accepted = %d, want exactly 37", run, len(result.Records))
		}
		if !result.BudgetExhausted || result.Status != RunPartial {
			t.Fatalf("run %d: exhausted/status = %v/%q, want true/partial", run, result.BudgetExhausted, result.Status)
		}
		fetched := 0
		for _, leg := range result.Legs {
			fetched += leg.Fetched
			if leg.Status != LegCapped {
				t.Fatalf("run %d: leg %s status = %q, want capped", run, leg.Provider, leg.Status)
			}
		}
		if fetched != 37 {
			t.Fatalf("run %d: leg fetched total = %d, want 37", run, fetched)
		}
	}
}

// Direct accounting: reserve waits for a settle broadcast, settle splits
// reserved into committed/remaining exactly, and saturation alone (without
// a leg being turned away) does not latch exhaustion.
func TestRunBudgetReserveWaitsAndSettlesExactly(t *testing.T) {
	budget := newRunBudget(3)
	ctx := context.Background()
	if got := budget.reserve(ctx, 2); got != 2 {
		t.Fatalf("first reserve = %d, want 2", got)
	}
	if got := budget.reserve(ctx, 5); got != 1 {
		t.Fatalf("second reserve = %d, want 1 (capped at remaining)", got)
	}
	waiting := make(chan int, 1)
	go func() { waiting <- budget.reserve(ctx, 2) }()
	// Free one unused slot; the waiter may take it now or when it runs —
	// either way it must eventually receive exactly that one slot.
	budget.settle(2, 1)
	select {
	case got := <-waiting:
		if got != 1 {
			t.Fatalf("waiting reserve = %d, want 1", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("waiting reserve never returned after settle")
	}
	budget.settle(1, 1) // the waiting leg's reservation, fully committed
	budget.settle(1, 0) // the second leg's reservation, fully released
	budget.mu.Lock()
	remaining, outstanding, committed := budget.remaining, budget.outstanding, budget.committed
	budget.mu.Unlock()
	if remaining != 1 || outstanding != 0 || committed != 2 {
		t.Fatalf("accounting = remaining %d, outstanding %d, committed %d, want 1/0/2", remaining, outstanding, committed)
	}
	if budget.isExhausted() {
		t.Fatal("exhausted before the cap was even committed")
	}
	// Commit the last slot naturally: saturation without a turned-away leg.
	if got := budget.reserve(ctx, 1); got != 1 {
		t.Fatalf("last reserve = %d, want 1", got)
	}
	budget.settle(1, 1)
	if budget.isExhausted() {
		t.Fatal("exhausted latched by natural saturation with no leg stopped by the cap")
	}
	// Now a leg still wanting records is turned away: that is exhaustion.
	// reserve alone no longer latches it (ctx-ended classifications must
	// not flip the flag) — runLeg's cap-stop classification marks it.
	if got := budget.reserve(ctx, 1); got != 0 {
		t.Fatalf("reserve past the spent cap = %d, want 0", got)
	}
	if budget.isExhausted() {
		t.Fatal("exhausted latched by reserve alone, before cap-stop classification")
	}
	budget.markStoppedByCap()
	if !budget.isExhausted() {
		t.Fatal("exhausted = false after a leg was stopped by the spent cap")
	}
}

func TestRuntimeContextBoundSelection(t *testing.T) {
	t.Run("explicit bound applies without caller deadline", func(t *testing.T) {
		engine := NewEngine(nil, WithMaxRuntime(2*time.Minute))
		if engine.MaxRuntime != 2*time.Minute {
			t.Fatalf("WithMaxRuntime not applied: %s", engine.MaxRuntime)
		}
		if got := engine.runtimeBound(context.Background()); got != 2*time.Minute {
			t.Fatalf("runtimeBound = %s, want 2m", got)
		}
	})

	t.Run("zero bound defaults only without caller deadline", func(t *testing.T) {
		engine := &Engine{}
		if got := engine.runtimeBound(context.Background()); got != DefaultMaxRuntime {
			t.Fatalf("runtimeBound = %s, want the %s default", got, DefaultMaxRuntime)
		}
	})

	t.Run("zero bound respects an existing caller deadline", func(t *testing.T) {
		engine := &Engine{}
		caller, cancelCaller := context.WithTimeout(context.Background(), time.Hour)
		defer cancelCaller()
		if got := engine.runtimeBound(caller); got != 0 {
			t.Fatalf("runtimeBound = %s, want 0 (no engine timer tightening the caller deadline)", got)
		}
		want, _ := caller.Deadline()
		derived, cancel := engine.runtimeContext(caller)
		defer cancel()
		got, ok := derived.Deadline()
		if !ok || !got.Equal(want) {
			t.Fatalf("derived deadline = %s (ok=%v), want the caller's %s untouched", got, ok, want)
		}
		if engineBoundExceeded(derived) {
			t.Fatal("live derived ctx already claims engine-bound expiry")
		}
	})

	t.Run("caller deadline sooner than explicit bound arms no earlier timer than the caller", func(t *testing.T) {
		engine := NewEngine(nil, WithMaxRuntime(time.Hour))
		caller, cancelCaller := context.WithTimeout(context.Background(), time.Minute)
		defer cancelCaller()
		// The explicit bound is armed, but parent propagation cancels the
		// derived ctx at the caller's sooner deadline with the caller's
		// cause (covered end-to-end by the caller-deadline run test).
		if got := engine.runtimeBound(caller); got != time.Hour {
			t.Fatalf("runtimeBound = %s, want the explicit 1h bound", got)
		}
	})

	t.Run("negative bound behaves like zero", func(t *testing.T) {
		engine := NewEngine(nil, WithMaxRuntime(-time.Second))
		if got := engine.runtimeBound(context.Background()); got != DefaultMaxRuntime {
			t.Fatalf("runtimeBound = %s, want the %s default", got, DefaultMaxRuntime)
		}
	})
}

func TestRunEngineRuntimeBoundStopsBlockingLegCapped(t *testing.T) {
	provider := newBlockingProvider("open")
	engine := NewEngine(NewRegistry(provider), WithMaxRuntime(50*time.Millisecond))
	engine.RetryDelay = func(int) time.Duration { return 0 }
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	results := startRun(engine, context.Background(), plan)
	result := awaitResult(t, results)
	leg := result.Legs[0]
	if leg.Status != LegCapped {
		t.Fatalf("leg status = %q, want capped (engine bound, not cancelled/failed)", leg.Status)
	}
	if leg.Error != nil {
		t.Fatalf("engine-bound leg carries a failure error: %+v", leg.Error)
	}
	if countNote(leg.Notes, engineRuntimeBoundNote) != 1 {
		t.Fatalf("notes = %+v, want exactly one %q", leg.Notes, engineRuntimeBoundNote)
	}
	if result.Status != RunPartial || result.BudgetExhausted {
		t.Fatalf("run status/exhausted = %q/%v, want partial/false", result.Status, result.BudgetExhausted)
	}
}

// Caller cancellation and caller deadlines keep LegCancelled semantics and
// are never relabeled as engine-bound expiry, whether the engine bound is
// explicit-but-later or the zero-bound default that must not tighten a
// caller deadline.
func TestRunCallerEndStillLegCancelledNotEngineBound(t *testing.T) {
	cases := []struct {
		name        string
		maxRuntime  time.Duration
		withTimeout bool
	}{
		{name: "caller deadline sooner than explicit engine bound", maxRuntime: time.Hour, withTimeout: true},
		{name: "zero engine bound with caller deadline", maxRuntime: 0, withTimeout: true},
		{name: "explicit caller cancellation", maxRuntime: time.Hour, withTimeout: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := newBlockingProvider("open")
			engine := NewEngine(NewRegistry(provider), WithMaxRuntime(tc.maxRuntime))
			engine.RetryDelay = func(int) time.Duration { return 0 }
			plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			cancelCtx := func() {}
			if tc.withTimeout {
				ctx, cancelCtx = context.WithTimeout(ctx, 50*time.Millisecond)
			} else {
				ctx, cancelCtx = context.WithCancel(ctx)
			}
			defer cancelCtx()
			results := startRun(engine, ctx, plan)
			if !tc.withTimeout {
				select {
				case <-provider.entered:
				case <-time.After(10 * time.Second):
					t.Fatal("blocking fetch never started")
				}
				cancelCtx()
			}
			result := awaitResult(t, results)
			leg := result.Legs[0]
			if leg.Status != LegCancelled {
				t.Fatalf("leg status = %q, want cancelled (caller end, not engine bound)", leg.Status)
			}
			if hasNoteFragment(leg.Notes, "engine runtime bound") {
				t.Fatalf("caller end mislabeled as engine bound: %+v", leg.Notes)
			}
			if result.Status != RunCancelled {
				t.Fatalf("run status = %q, want cancelled", result.Status)
			}
		})
	}
}

// A leg parked in reserve (its fetch would be the next one) ends by the
// engine bound too: capped with the engine note, never fetched, and the cap
// is not claimed exhausted because nothing was committed. The budget's only
// slot is held by the test itself, so the waiting leg's outcome does not
// depend on leg scheduling.
func TestRunLegEngineBoundWhileWaitingForBudget(t *testing.T) {
	beta := testProvider("beta", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "b1", Title: "Beta"}}, Total: intPointer(1)})
	engine := NewEngine(NewRegistry(beta), WithMaxRuntime(50*time.Millisecond))
	engine.RetryDelay = func(int) time.Duration { return 0 }
	budget := newRunBudget(1)
	if got := budget.reserve(context.Background(), 1); got != 1 {
		t.Fatalf("holder reserve = %d, want 1", got)
	}
	ctx, cancel := engine.runtimeContext(context.Background())
	defer cancel()
	leg := PlannedLeg{
		Provider: "beta", Cap: 10, PageSize: 1,
		Translated: TranslatedQuery{Provider: "beta"},
	}
	results := make(chan LegResult, 1)
	go func() {
		results <- engine.runLeg(ctx, beta, leg, func(Progress) {}, budget)
	}()
	var result LegResult
	select {
	case result = <-results:
	case <-time.After(10 * time.Second):
		t.Fatal("waiting leg did not return at the engine bound")
	}
	if result.Status != LegCapped {
		t.Fatalf("leg status = %q, want capped by the engine bound", result.Status)
	}
	if countNote(result.Notes, engineRuntimeBoundNote) != 1 {
		t.Fatalf("notes = %+v, want the engine-bound note", result.Notes)
	}
	if hasNoteFragment(result.Notes, "run record budget exhausted") {
		t.Fatalf("engine-bound wait mislabeled as budget exhaustion: %+v", result.Notes)
	}
	beta.mu.Lock()
	betaCalls := len(beta.calls)
	beta.mu.Unlock()
	if betaCalls != 0 {
		t.Fatalf("beta fetched %d times, want 0 (it never left the budget wait)", betaCalls)
	}
	if budget.isExhausted() {
		t.Fatal("engine-bound wait claimed budget exhaustion with nothing committed")
	}
	// Release the holder slot unused; accounting returns to a clean state.
	budget.settle(1, 0)
}

func TestRunTruncatesOversizedRecordFields(t *testing.T) {
	authors := make([]string, 250)
	for i := range authors {
		authors[i] = fmt.Sprintf("Author %d %s", i, strings.Repeat("x", 600))
	}
	oversized := Record{
		ProviderID: "big-1",
		Title:      strings.Repeat("é", maxRecordTitleRunes+5),
		Abstract:   strings.Repeat("b", maxRecordAbstractRunes+10),
		Venue:      strings.Repeat("v", maxRecordVenueRunes+10),
		Type:       strings.Repeat("t", maxRecordTypeRunes+10),
		URL:        "https://example.test/" + strings.Repeat("u", maxRecordURLRunes),
		DOI:        strings.Repeat("d", maxRecordDOIRunes+10),
		Authors:    authors,
	}
	second := Record{ProviderID: "big-2", Title: strings.Repeat("y", maxRecordTitleRunes+100)}
	normal := Record{
		ProviderID: "normal-1", Title: "Normal title", Abstract: "Short abstract.",
		Venue: "A venue", Type: "article", URL: "https://example.test/x", DOI: "10.1/normal",
		Authors: []string{"Ada Rossi"},
	}
	provider := testProvider("open", Capabilities{MaxPageSize: 100, MaxRecords: 100},
		Batch{Records: []Record{oversized, second, normal}, Total: intPointer(3)})
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 3 {
		t.Fatalf("records = %d, want 3 (size truncation never drops): %+v", len(result.Records), result.Records)
	}
	big := result.Records[0]
	checks := []struct {
		name  string
		value string
		want  int
	}{
		{"title", big.Title, maxRecordTitleRunes},
		{"abstract", big.Abstract, maxRecordAbstractRunes},
		{"venue", big.Venue, maxRecordVenueRunes},
		{"type", big.Type, maxRecordTypeRunes},
		{"url", big.URL, maxRecordURLRunes},
		{"doi", big.DOI, maxRecordDOIRunes},
	}
	for _, check := range checks {
		if got := utf8.RuneCountInString(check.value); got != check.want {
			t.Errorf("%s runes = %d, want %d", check.name, got, check.want)
		}
		if !utf8.ValidString(check.value) {
			t.Errorf("%s is not valid UTF-8 after truncation", check.name)
		}
	}
	if big.Title == "" || []rune(big.Title)[0] != 'é' {
		t.Fatalf("title prefix not preserved on a rune boundary: %q...", big.Title[:10])
	}
	if len(big.Authors) != maxRecordAuthors {
		t.Fatalf("authors = %d, want %d", len(big.Authors), maxRecordAuthors)
	}
	for i, author := range big.Authors {
		if got := utf8.RuneCountInString(author); got != maxRecordAuthorNameRunes {
			t.Fatalf("authors[%d] runes = %d, want %d", i, got, maxRecordAuthorNameRunes)
		}
	}
	if got := utf8.RuneCountInString(result.Records[1].Title); got != maxRecordTitleRunes {
		t.Fatalf("second oversized title runes = %d, want %d", got, maxRecordTitleRunes)
	}
	if result.Records[2].Title != normal.Title || result.Records[2].Abstract != normal.Abstract ||
		result.Records[2].URL != normal.URL || result.Records[2].DOI != normal.DOI ||
		len(result.Records[2].Authors) != 1 || result.Records[2].Authors[0] != "Ada Rossi" {
		t.Fatalf("normal record was altered: %+v", result.Records[2])
	}
	if count := countNote(result.Legs[0].Notes, truncatedRecordNote); count != 1 {
		t.Fatalf("truncation note count = %d, want exactly 1: %+v", count, result.Legs[0].Notes)
	}
	if result.Legs[0].Status != LegComplete || result.Status != RunSucceeded {
		t.Fatalf("leg/run = %q/%q, want complete/succeeded", result.Legs[0].Status, result.Status)
	}
}

func TestResolveTruncatesOversizedRecordFields(t *testing.T) {
	record := Record{
		ProviderID: "known-id",
		Title:      strings.Repeat("t", maxRecordTitleRunes+50),
		Abstract:   strings.Repeat("a", maxRecordAbstractRunes+50),
	}
	fake := NewFake(record)
	engine := testEngine(fake)
	resolved, err := engine.Resolve(context.Background(), "fake", Identifier{ProviderID: "known-id"})
	if err != nil {
		t.Fatal(err)
	}
	if got := utf8.RuneCountInString(resolved.Title); got != maxRecordTitleRunes {
		t.Fatalf("resolved title runes = %d, want %d", got, maxRecordTitleRunes)
	}
	if got := utf8.RuneCountInString(resolved.Abstract); got != maxRecordAbstractRunes {
		t.Fatalf("resolved abstract runes = %d, want %d", got, maxRecordAbstractRunes)
	}
}

// ProviderIDs differing only beyond the truncation cap collapse to one
// retained record: dedupe keys on the stored (truncated) identity. (#45)
func TestRunDedupesProviderIDsAfterTruncation(t *testing.T) {
	prefix := strings.Repeat("a", maxRecordProviderIDRunes)
	provider := testProvider("open", Capabilities{MaxPageSize: 100, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: prefix + "-1", Title: "One"},
			{ProviderID: prefix + "-2", Title: "Two"},
			{ProviderID: prefix + "-1", Title: "One again"},
		}, Total: intPointer(3)})
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 1 {
		t.Fatalf("accepted = %d, want 1 (post-truncation duplicates dropped): %+v", len(result.Records), result.Records)
	}
	if got := utf8.RuneCountInString(result.Records[0].ProviderID); got != maxRecordProviderIDRunes {
		t.Fatalf("retained ProviderID runes = %d, want %d", got, maxRecordProviderIDRunes)
	}
}

// reserve() alone must never latch exhaustion: only the runLeg cap-stop
// classification marks it (ctx-ended legs must not flip the flag). (#45)
func TestRunBudgetExhaustedOnlyWhenMarked(t *testing.T) {
	budget := newRunBudget(2)
	reserved := budget.reserve(context.Background(), 2)
	if reserved != 2 {
		t.Fatalf("reserve = %d, want 2", reserved)
	}
	budget.settle(2, 2)
	if got := budget.reserve(context.Background(), 1); got != 0 {
		t.Fatalf("reserve at cap = %d, want 0", got)
	}
	if budget.isExhausted() {
		t.Fatal("exhausted latched by reserve alone, before any cap-stop classification")
	}
	budget.markStoppedByCap()
	if !budget.isExhausted() {
		t.Fatal("exhausted = false after markStoppedByCap at committed cap")
	}
}

// A nil context is a caller error by convention, but Run must not panic on
// it (runtime derivation treats it as Background). (#45)
func TestRunWithNilContextDoesNotPanic(t *testing.T) {
	engine := testEngine(NewFake(Record{ProviderID: "n1", Title: "NilCtx"}))
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(nil, plan)
	if result.Status != RunSucceeded || len(result.Records) != 1 {
		t.Fatalf("nil-ctx run = status %q records %d, want succeeded/1", result.Status, len(result.Records))
	}
}

// A leg still waiting for a concurrency slot when the ENGINE bound fires
// must end capped with the bound note, not cancelled (which would also
// poison the run status to RunCancelled). Issue #41.
func TestRunEngineBoundSlotWaiterIsCappedNotCancelled(t *testing.T) {
	alpha := newBlockingProvider("alpha")
	// Beta blocks too: whichever goroutine wins the single slot blocks in
	// Fetch until the bound, and the other is the slot waiter — either way
	// both legs must end capped, never cancelled.
	beta := newBlockingProvider("beta")
	engine := NewEngine(NewRegistry(alpha, beta), WithMaxRuntime(50*time.Millisecond), WithConcurrency(1))
	plan, err := engine.Plan(Request{
		Purpose: PurposeHarvest, Providers: []string{"alpha", "beta"},
		Query: testQuery(), Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	results := startRun(engine, context.Background(), plan)
	// Whichever leg won the only slot is now inside Fetch; the other is
	// the slot waiter this test targets. (Waiting on alpha specifically
	// deadlocks when alpha is the waiter: it exits via ctx without
	// ever entering Fetch.)
	select {
	case <-alpha.entered:
	case <-beta.entered:
	}
	result := awaitResult(t, results)
	if len(result.Legs) != 2 {
		t.Fatalf("legs = %d, want 2", len(result.Legs))
	}
	for _, leg := range result.Legs {
		if leg.Status != LegCapped {
			t.Fatalf("leg %s status = %q, want capped (engine bound): %+v", leg.Provider, leg.Status, leg)
		}
		if leg.Error != nil {
			t.Fatalf("leg %s engine-bound error = %+v, want nil", leg.Provider, leg.Error)
		}
		if countNote(leg.Notes, engineRuntimeBoundNote) != 1 {
			t.Fatalf("leg %s notes = %+v, want exactly one bound note", leg.Provider, leg.Notes)
		}
	}
	if result.Status == RunCancelled {
		t.Fatalf("run status = cancelled, want non-cancelled (engine bound only): %+v", result.Legs)
	}
}

// lateProvider ignores ctx in Fetch and returns a final page only when
// released, modelling a provider that answers after the engine bound.
type lateProvider struct {
	descriptor Descriptor
	entered    chan struct{}
	release    chan struct{}
	enterOnce  sync.Once
}

func (p *lateProvider) Describe() Descriptor { return p.descriptor }
func (p *lateProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}
func (p *lateProvider) Fetch(_ context.Context, _ TranslatedQuery, _ Cursor, _ int) (Batch, error) {
	p.enterOnce.Do(func() { close(p.entered) })
	<-p.release
	return Batch{Records: []Record{{ProviderID: "late-1", Title: "Late"}}, Total: intPointer(1)}, nil
}

// Engine expiry during a successful serve must not classify as a natural
// completion: the retained record stays, the leg ends capped with the
// bound note. Issue #41.
func TestRunEngineBoundDuringServeIsCappedNotComplete(t *testing.T) {
	provider := &lateProvider{
		descriptor: Descriptor{
			Key: "late", Label: "late", Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 100, MaxRecords: 10000},
		},
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	engine := NewEngine(NewRegistry(provider), WithMaxRuntime(30*time.Millisecond))
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	results := startRun(engine, context.Background(), plan)
	<-provider.entered
	time.Sleep(60 * time.Millisecond) // let the 30ms engine bound fire first
	close(provider.release)
	result := awaitResult(t, results)
	leg := result.Legs[0]
	if leg.Status != LegCapped {
		t.Fatalf("leg status = %q, want capped (engine bound during serve)", leg.Status)
	}
	if len(result.Records) != 1 || result.Records[0].ProviderID != "late-1" {
		t.Fatalf("records = %+v, want the late record retained", result.Records)
	}
	if countNote(leg.Notes, engineRuntimeBoundNote) != 1 {
		t.Fatalf("notes = %+v, want exactly one bound note", leg.Notes)
	}
	if result.Status == RunSucceeded || result.Status == RunCancelled {
		t.Fatalf("run status = %q, want partial (capped leg, caller ctx alive)", result.Status)
	}
}
