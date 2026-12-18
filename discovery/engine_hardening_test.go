package discovery

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// hardeningFetchProvider is a provider whose Fetch is supplied by the test.
type hardeningFetchProvider struct {
	key   string
	fetch func(context.Context, Cursor, int) (Batch, error)
}

func (p *hardeningFetchProvider) Describe() Descriptor {
	return Descriptor{
		Key: p.key, Label: p.key, Version: "hardening-v1", Available: true,
		Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
		Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 10, MaxRecords: 100},
	}
}

func (p *hardeningFetchProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.key, Query: query.Boolean()}, nil
}

func (p *hardeningFetchProvider) Fetch(ctx context.Context, _ TranslatedQuery, cursor Cursor, pageSize int) (Batch, error) {
	return p.fetch(ctx, cursor, pageSize)
}

func hardeningLeg(provider string, cap, pageSize int) PlannedLeg {
	return PlannedLeg{
		Provider: provider, Label: provider, Cap: cap, CapSource: "request", PageSize: pageSize,
		Translated: TranslatedQuery{Provider: provider, Query: "science"},
	}
}

func hardeningPlan(totalLimit int, legs ...PlannedLeg) Plan {
	return Plan{
		Purpose: PurposeHarvest, Query: testQuery(), QueryText: testQuery().Boolean(),
		Legs: legs, Warnings: []string{}, TotalLimit: totalLimit,
	}
}

func hardeningNoteContains(notes []string, want string) bool {
	for _, note := range notes {
		if strings.Contains(note, want) {
			return true
		}
	}
	return false
}

func TestRunHardeningPanicInFetchFailsLegAndKeepsOtherLeg(t *testing.T) {
	panicking := &hardeningFetchProvider{
		key: "panicfetch",
		fetch: func(context.Context, Cursor, int) (Batch, error) {
			panic("boom secret-token-123")
		},
	}
	good := NewFake(
		Record{ProviderID: "g1", Title: "Kept one"},
		Record{ProviderID: "g2", Title: "Kept two"},
	)
	good.Key = "good"
	engine := testEngine(panicking, good)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if result.Legs[0].Status != LegFailed || result.Legs[0].Error == nil {
		t.Fatalf("panicking leg = %+v, want failed with an error", result.Legs[0])
	}
	message := result.Legs[0].Error.Message
	if result.Legs[0].Error.Code != CodeProvider || !strings.Contains(message, "panicked") ||
		strings.Contains(message, "secret-token-123") || strings.Contains(message, "boom") {
		t.Fatalf("panic error not sanitized: %+v", result.Legs[0].Error)
	}
	if result.Legs[1].Status != LegComplete || len(result.Records) != 2 || result.Status != RunPartial {
		t.Fatalf("other leg not preserved: %+v records=%d status=%q", result.Legs[1], len(result.Records), result.Status)
	}
}

func TestRunHardeningPanicInCallbackFailsLegAndKeepsRecords(t *testing.T) {
	fake := NewFake(
		Record{ProviderID: "1", Title: "One"},
		Record{ProviderID: "2", Title: "Two"},
	)
	beta := NewFake(Record{ProviderID: "b1", Title: "Beta"})
	beta.Key = "beta"
	engine := testEngine(fake, beta)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		if event.Provider == "fake" {
			panic("callback secret-token-456")
		}
	})
	if result.Legs[0].Status != LegFailed || result.Legs[0].Error == nil || result.Legs[0].Fetched != 1 {
		t.Fatalf("callback-panic leg = %+v, want failed after one accepted record", result.Legs[0])
	}
	if strings.Contains(result.Legs[0].Error.Message, "secret-token-456") {
		t.Fatalf("callback panic leaked into error: %+v", result.Legs[0].Error)
	}
	if result.Legs[1].Status != LegComplete || len(result.Records) != 2 || result.Status != RunPartial {
		t.Fatalf("other leg not preserved: %+v records=%d status=%q", result.Legs[1], len(result.Records), result.Status)
	}
}

func TestRunHardeningPanicInRetryDelayFailsLeg(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "Eventually"}}, Total: intPointer(1)})
	provider.errors = []error{
		&ProviderError{Provider: "open", Code: CodeTemporary, Message: "try again", Retryable: true},
		nil,
	}
	provider.batches = []Batch{{}, provider.batches[0]}
	engine := testEngine(provider)
	engine.RetryDelay = func(int) time.Duration { panic("retry secret-token-789") }
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, TotalLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if result.Legs[0].Status != LegFailed || result.Legs[0].Error == nil || len(provider.calls) != 1 {
		t.Fatalf("retry-delay panic leg = %+v calls=%d, want failed after one fetch", result.Legs[0], len(provider.calls))
	}
	if strings.Contains(result.Legs[0].Error.Message, "secret-token-789") {
		t.Fatalf("retry-delay panic leaked into error: %+v", result.Legs[0].Error)
	}
}

func TestRunHardeningPanicReleasesBudgetReservation(t *testing.T) {
	panicking := &hardeningFetchProvider{
		key: "panicfetch",
		fetch: func(context.Context, Cursor, int) (Batch, error) {
			panic("boom")
		},
	}
	engine := testEngine(panicking)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, TotalLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	budget := newRunBudget(5)
	result := engine.runLeg(context.Background(), panicking, plan.Legs[0], func(Progress) {}, budget)
	if result.Status != LegFailed {
		t.Fatalf("runLeg panic status = %q, want failed: %+v", result.Status, result)
	}
	if budget.remaining != 5 {
		t.Fatalf("budget remaining = %d after panic, want 5 (reservation released exactly once)", budget.remaining)
	}
}

func TestRunHardeningHandcraftedPlanCapNotPositive(t *testing.T) {
	for _, capValue := range []int{-3, 0} {
		provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 100},
			Batch{Records: []Record{{ProviderID: "1", Title: "Never fetched"}}, Total: intPointer(1)})
		engine := testEngine(provider)
		plan := hardeningPlan(0, hardeningLeg("open", capValue, 2))
		result := engine.Run(context.Background(), plan)
		if len(provider.calls) != 0 {
			t.Fatalf("cap %d: fetch called %d times, want no fetch", capValue, len(provider.calls))
		}
		if result.Legs[0].Status != LegCapped || result.Legs[0].Fetched != 0 || len(result.Records) != 0 {
			t.Fatalf("cap %d: leg = %+v records=%d, want capped without fetching", capValue, result.Legs[0], len(result.Records))
		}
		if result.Plan.Legs[0].Cap != 0 || result.Status != RunPartial {
			t.Fatalf("cap %d: effective plan/status = %+v/%q, want cap 0/partial", capValue, result.Plan.Legs[0], result.Status)
		}
		if !hardeningNoteContains(result.Legs[0].Notes, "without fetching") {
			t.Fatalf("cap %d: notes = %+v, want a without-fetching note", capValue, result.Legs[0].Notes)
		}
		if plan.Legs[0].Cap != capValue {
			t.Fatalf("cap %d: caller's plan mutated to %d", capValue, plan.Legs[0].Cap)
		}
	}
}

func TestRunHardeningHandcraftedPlanPageSizeNormalizedAndClamped(t *testing.T) {
	for _, pageSize := range []int{0, -7, 1_000_000} {
		provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 100},
			Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 2}, Total: intPointer(3)},
			Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}, Total: intPointer(3)},
		)
		engine := testEngine(provider)
		plan := hardeningPlan(0, hardeningLeg("open", 10, pageSize))
		result := engine.Run(context.Background(), plan)
		if len(provider.pageSizes) == 0 || provider.pageSizes[0] != 2 {
			t.Fatalf("page size %d: fetch page sizes = %v, want first fetch at provider max 2", pageSize, provider.pageSizes)
		}
		if result.Legs[0].PageSize != 2 || result.Plan.Legs[0].PageSize != 2 {
			t.Fatalf("page size %d: leg/plan page size = %d/%d, want 2", pageSize, result.Legs[0].PageSize, result.Plan.Legs[0].PageSize)
		}
		if result.Legs[0].Status != LegComplete || len(result.Records) != 3 {
			t.Fatalf("page size %d: leg = %+v records=%d, want complete with 3 records", pageSize, result.Legs[0], len(result.Records))
		}
	}
}

func TestRunHardeningHandcraftedPlanHugeCapClampedToProviderCeiling(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 3},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 2}, Total: intPointer(4)},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}, {ProviderID: "4", Title: "Four"}}, HasMore: true, Next: Cursor{Offset: 4}, Total: intPointer(4)},
	)
	engine := testEngine(provider)
	plan := hardeningPlan(0, hardeningLeg("open", 999_999_999, 2))
	result := engine.Run(context.Background(), plan)
	if result.Legs[0].Cap != 3 || result.Legs[0].CapSource != "provider_ceiling" {
		t.Fatalf("leg cap = %d (%q), want clamped 3 (provider_ceiling)", result.Legs[0].Cap, result.Legs[0].CapSource)
	}
	if result.Plan.Legs[0].Cap != 3 || plan.Legs[0].Cap != 999_999_999 {
		t.Fatalf("effective/caller cap = %d/%d, want 3/999999999", result.Plan.Legs[0].Cap, plan.Legs[0].Cap)
	}
	if len(result.Records) != 3 || result.Legs[0].Status != LegCapped {
		t.Fatalf("records=%d leg=%+v, want 3 records capped at the provider ceiling", len(result.Records), result.Legs[0])
	}
}

func TestRunHardeningHandcraftedPlanTotalLimitClamped(t *testing.T) {
	for _, tc := range []struct {
		name       string
		totalLimit int
		want       int
	}{
		{name: "negative becomes no cap", totalLimit: -5, want: 0},
		{name: "huge clamps to maximum", totalLimit: 10_000_000, want: 1_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
				Batch{Records: []Record{
					{ProviderID: "1", Title: "One"},
					{ProviderID: "2", Title: "Two"},
					{ProviderID: "3", Title: "Three"},
				}, Total: intPointer(3)})
			engine := testEngine(provider)
			plan := hardeningPlan(tc.totalLimit, hardeningLeg("open", 10, 10))
			result := engine.Run(context.Background(), plan)
			if result.Plan.TotalLimit != tc.want {
				t.Fatalf("effective TotalLimit = %d, want %d", result.Plan.TotalLimit, tc.want)
			}
			if len(result.Records) != 3 || result.BudgetExhausted || result.Status != RunSucceeded {
				t.Fatalf("result records=%d exhausted=%v status=%q, want 3/false/succeeded",
					len(result.Records), result.BudgetExhausted, result.Status)
			}
		})
	}
}

func TestRunHardeningHandcraftedPlanTooManyLegsDoNotLaunch(t *testing.T) {
	providers := make([]Provider, 0, 10)
	legs := make([]PlannedLeg, 0, 10)
	for index := 0; index < 10; index++ {
		key := fmt.Sprintf("fake%d", index)
		fake := NewFake(Record{ProviderID: "1", Title: fmt.Sprintf("Title %d", index)})
		fake.Key = key
		providers = append(providers, fake)
		legs = append(legs, hardeningLeg(key, 10, 2))
	}
	engine := testEngine(providers...)
	result := engine.Run(context.Background(), hardeningPlan(0, legs...))
	if len(result.Legs) != 10 || len(result.Records) != 8 {
		t.Fatalf("legs=%d records=%d, want 10 legs and 8 launched records", len(result.Legs), len(result.Records))
	}
	for index, leg := range result.Legs {
		if index < MaxProviders {
			if leg.Status != LegComplete || leg.Fetched != 1 {
				t.Fatalf("leg %d = %+v, want complete with 1 record", index, leg)
			}
			continue
		}
		if leg.Status != LegSkipped || !hardeningNoteContains(leg.Notes, "maximum number of providers") {
			t.Fatalf("excess leg %d = %+v, want skipped with the run-entry note", index, leg)
		}
	}
	if result.Status != RunPartial {
		t.Fatalf("run status = %q, want partial (skipped excess legs)", result.Status)
	}
}

func TestRunHardeningPlannedPlanUnchangedByRevalidation(t *testing.T) {
	engine := testEngine(NewFake(
		Record{ProviderID: "1", Title: "One"},
		Record{ProviderID: "2", Title: "Two"},
	))
	plan, err := engine.Plan(Request{
		Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 1, TotalLimit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if result.Plan.Digest != plan.Digest || result.Plan.TotalLimit != plan.TotalLimit ||
		!reflect.DeepEqual(result.Plan.Legs, plan.Legs) {
		t.Fatalf("revalidation changed a planned plan: planned=%+v effective=%+v", plan, result.Plan)
	}
	if result.Status != RunSucceeded || len(result.Records) != 2 {
		t.Fatalf("planned run = status %q records %d, want succeeded/2", result.Status, len(result.Records))
	}
}

func TestRunHardeningSlotAcquisitionIsCtxAware(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	started := make(chan struct{})
	var once sync.Once
	blocking := func(key string) *hardeningFetchProvider {
		return &hardeningFetchProvider{
			key: key,
			fetch: func(ctx context.Context, _ Cursor, _ int) (Batch, error) {
				mu.Lock()
				calls++
				mu.Unlock()
				once.Do(func() { close(started) })
				<-ctx.Done()
				return Batch{}, ctx.Err()
			},
		}
	}
	engine := NewEngine(NewRegistry(blocking("blocka"), blocking("blockb")), WithConcurrency(1))
	engine.RetryDelay = func(int) time.Duration { return 0 }
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resultCh := make(chan Result, 1)
	go func() { resultCh <- engine.Run(ctx, plan) }()
	<-started
	cancel()
	var result Result
	select {
	case result = <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after cancellation while a leg waited for a slot")
	}
	if result.Status != RunCancelled {
		t.Fatalf("run status = %q, want cancelled: %+v", result.Status, result)
	}
	for _, leg := range result.Legs {
		if leg.Status != LegCancelled {
			t.Fatalf("leg = %+v, want cancelled (slot waiter and blocked leg alike)", leg)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("fetch calls = %d, want 1: the slot-waiting leg must be cancelled without fetching", calls)
	}
}

func TestRunHardeningCancelOnFinalPageIsCancelledWithRecords(t *testing.T) {
	cases := []struct {
		name    string
		limit   int
		batch   Batch
		wantRec int
	}{
		{
			name:  "cancel during final page wins over complete",
			limit: 10,
			batch: Batch{
				Records: []Record{{ProviderID: "1", Title: "One"}},
				Total:   intPointer(1),
			},
			wantRec: 1,
		},
		{
			name:  "cancel during cap-reaching page wins over capped",
			limit: 2,
			batch: Batch{
				Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}},
				HasMore: true, Next: Cursor{Offset: 2}, Total: intPointer(5),
			},
			wantRec: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			provider := &hardeningFetchProvider{
				key: "open",
				fetch: func(context.Context, Cursor, int) (Batch, error) {
					cancel()
					return tc.batch, nil
				},
			}
			engine := testEngine(provider)
			plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: tc.limit, PageSize: 2})
			if err != nil {
				t.Fatal(err)
			}
			result := engine.Run(ctx, plan)
			if result.Legs[0].Status != LegCancelled || result.Legs[0].Error == nil {
				t.Fatalf("leg = %+v, want cancelled with an error set", result.Legs[0])
			}
			if result.Legs[0].Fetched != tc.wantRec || len(result.Records) != tc.wantRec {
				t.Fatalf("fetched/records = %d/%d, want %d retained", result.Legs[0].Fetched, len(result.Records), tc.wantRec)
			}
			if result.Status != RunCancelled {
				t.Fatalf("run status = %q, want cancelled consistent with its leg", result.Status)
			}
		})
	}
}

func TestProgressHardeningCallbackMutationDoesNotReachResult(t *testing.T) {
	year := 2020
	openAccess := true
	fake := NewFake(Record{
		ProviderID: "1", Title: "Original", Year: &year, Authors: []string{"Ann"},
		OpenAccess: &openAccess,
		Metadata:   map[string]map[string]string{"fake": {"doi": "10.1/x"}},
	})
	engine := testEngine(fake)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	events := 0
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		events++
		record := &event.Records[0]
		record.Title = "Changed"
		record.Metadata["fake"]["doi"] = "hacked"
		record.Metadata["evil"] = map[string]string{"x": "y"}
		record.Authors[0] = "Mallory"
		*record.Year = 1999
		*record.OpenAccess = false
	})
	if events != 1 || len(result.Records) != 1 {
		t.Fatalf("events/records = %d/%d, want 1/1", events, len(result.Records))
	}
	record := result.Records[0]
	if record.Title != "Original" || record.Metadata["fake"]["doi"] != "10.1/x" || len(record.Metadata) != 1 ||
		record.Authors[0] != "Ann" || *record.Year != 2020 || *record.OpenAccess != true {
		t.Fatalf("callback mutation reached the result: %+v", record)
	}
}

// hardeningReentrantProvider re-registers another provider from inside
// Describe when armed, which deadlocks if Describe runs under the registry
// read lock.
type hardeningReentrantProvider struct {
	key      string
	registry *Registry
	armed    bool
}

func (p *hardeningReentrantProvider) Describe() Descriptor {
	if p.armed {
		p.armed = false
		late := NewFake(Record{ProviderID: "late", Title: "Late"})
		late.Key = "latefake"
		p.registry.Register(late)
	}
	return Descriptor{
		Key: p.key, Label: p.key, Version: "hardening-v1", Available: true,
		Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
		Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 10, MaxRecords: 100},
	}
}

func (p *hardeningReentrantProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.key, Query: query.Boolean()}, nil
}

func (p *hardeningReentrantProvider) Fetch(context.Context, TranslatedQuery, Cursor, int) (Batch, error) {
	return Batch{}, nil
}

func TestRegistryHardeningDescribeRunsOutsideLock(t *testing.T) {
	registry := NewRegistry()
	provider := &hardeningReentrantProvider{key: "reentrant", registry: registry}
	registry.Register(provider)

	provider.armed = true
	descriptorCh := make(chan []Descriptor, 1)
	go func() { descriptorCh <- registry.Descriptors() }()
	select {
	case descriptors := <-descriptorCh:
		if len(descriptors) != 1 || descriptors[0].Key != "reentrant" {
			t.Fatalf("descriptors = %+v, want the snapshot taken before the re-entrant registration", descriptors)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Descriptors deadlocked: Describe ran under the registry lock")
	}
	if keys := registry.Keys(); len(keys) != 2 || keys[1] != "latefake" {
		t.Fatalf("keys after re-entrant registration = %v, want [reentrant latefake]", keys)
	}

	provider.armed = true
	keyCh := make(chan []string, 1)
	go func() { keyCh <- registry.DefaultKeys() }()
	select {
	case keys := <-keyCh:
		if len(keys) != 2 || keys[0] != "reentrant" || keys[1] != "latefake" {
			t.Fatalf("default keys = %v, want [reentrant latefake]", keys)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DefaultKeys deadlocked: Describe ran under the registry lock")
	}
}

// describePanicProvider panics in Describe, exercising revalidation's
// panic path: the leg must fail without launching, but its Cap/PageSize in
// the effective plan must still be clamped with the default bounds. (#45)
type describePanicProvider struct{}

func (describePanicProvider) Describe() Descriptor { panic("describe boom") }
func (describePanicProvider) Translate(Query) (TranslatedQuery, error) {
	return TranslatedQuery{}, nil
}
func (describePanicProvider) Fetch(context.Context, TranslatedQuery, Cursor, int) (Batch, error) {
	return Batch{}, nil
}

func TestRunClampsLegWhoseDescribePanics(t *testing.T) {
	// Register() keys providers by Describe(), which panics here, so seed
	// the registry white-box (same-package test).
	registry := &Registry{
		providers: map[string]Provider{"panicdesc": describePanicProvider{}},
		order:     []string{"panicdesc"},
	}
	engine := NewEngine(registry)
	plan := Plan{Legs: []PlannedLeg{{
		Provider: "panicdesc", Cap: 999_999_999, CapSource: "request", PageSize: 0,
		Translated: TranslatedQuery{Provider: "panicdesc"},
	}}}
	result := engine.Run(context.Background(), plan)
	if len(result.Legs) != 1 {
		t.Fatalf("legs = %+v, want 1", result.Legs)
	}
	effective := result.Plan.Legs[0]
	if effective.Cap != GlobalCeiling {
		t.Fatalf("clamped Cap = %d, want engine ceiling %d (Describe panic must not skip clamping)", effective.Cap, GlobalCeiling)
	}
	if effective.PageSize != DefaultPageSize {
		t.Fatalf("clamped PageSize = %d, want default %d", effective.PageSize, DefaultPageSize)
	}
	if result.Legs[0].Status == LegComplete {
		t.Fatalf("panic-describe leg completed; want failed/skipped: %+v", result.Legs[0])
	}
}
