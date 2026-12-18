package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type scriptedProvider struct {
	descriptor Descriptor
	batches    []Batch
	errors     []error
	translate  func(Query) (TranslatedQuery, error)

	mu           sync.Mutex
	calls        []Cursor
	pageSizes    []int
	translations []TranslatedQuery
}

func (p *scriptedProvider) Describe() Descriptor { return p.descriptor }

func (p *scriptedProvider) Translate(query Query) (TranslatedQuery, error) {
	if p.translate != nil {
		return p.translate(query)
	}
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}

func (p *scriptedProvider) Fetch(_ context.Context, translated TranslatedQuery, cursor Cursor, pageSize int) (Batch, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := len(p.calls)
	p.calls = append(p.calls, cursor)
	p.pageSizes = append(p.pageSizes, pageSize)
	p.translations = append(p.translations, translated)
	if index < len(p.errors) && p.errors[index] != nil {
		return Batch{}, p.errors[index]
	}
	if index >= len(p.batches) {
		return Batch{Total: intPointer(0)}, nil
	}
	return p.batches[index], nil
}

func intPointer(value int) *int { return &value }

func testProvider(key string, caps Capabilities, batches ...Batch) *scriptedProvider {
	return &scriptedProvider{
		descriptor: Descriptor{
			Key: key, Label: key, Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required", Capabilities: caps,
		},
		batches: batches,
	}
}

func testQuery() Query {
	from, to := 2015, 2024
	return Query{
		Concepts: []Concept{
			{Terms: []string{"weed segmentation", "weed mapping"}, Operator: "OR"},
			{Terms: []string{"uav"}, Operator: "AND"},
		},
		FromYear: &from, ToYear: &to, Languages: []string{"EN"}, OpenAccess: true,
	}
}

func testEngine(providers ...Provider) *Engine {
	engine := NewEngine(NewRegistry(providers...))
	engine.RetryDelay = func(int) time.Duration { return 0 }
	return engine
}

func TestQueryRendersDeterministicBooleanText(t *testing.T) {
	rendered := testQuery().Boolean()
	want := `("weed segmentation" OR "weed mapping") AND uav`
	if rendered != want {
		t.Fatalf("boolean text = %q, want %q", rendered, want)
	}
	normalized := testQuery().Normalize()
	if len(normalized.Languages) != 1 || normalized.Languages[0] != "en" {
		t.Fatalf("languages were not normalized: %+v", normalized.Languages)
	}
}

func TestQuerySanitizesProviderSyntax(t *testing.T) {
	query := Query{Concepts: []Concept{{Terms: []string{"weed, crop: UAV (test)"}}}}
	if err := query.Validate(); err != nil {
		t.Fatalf("a protocol-valid term was rejected: %v", err)
	}
	safe, changed := query.Sanitized()
	if changed != 1 || len(safe.Concepts) != 1 || len(safe.Concepts[0].Terms) != 1 {
		t.Fatalf("sanitization did not report the change: %+v %d", safe, changed)
	}
	if strings.ContainsAny(safe.Concepts[0].Terms[0], `,|"():`) {
		t.Fatalf("provider syntax survived sanitization: %q", safe.Concepts[0].Terms[0])
	}
}

func TestTitleKeyKeepsNonLatinTitles(t *testing.T) {
	year := 2024
	if TitleKey("æ‚è‰åˆ†å‰²") == "" {
		t.Fatal("CJK title folded to an empty key")
	}
	record := Record{Title: "æ‚è‰åˆ†å‰²", Year: &year}
	if record.Key() == "" {
		t.Fatal("CJK record lost its duplicate key")
	}
	anonymous := Record{ProviderID: "x"}
	if anonymous.Key() != "" {
		t.Fatalf("record without a title or DOI produced a key: %q", anonymous.Key())
	}
	records := []Record{
		{ProviderID: "1", Title: "æ‚è‰åˆ†å‰²", Year: &year},
		{ProviderID: "2", Title: "æ‚è‰åˆ†å‰²", Year: &year},
		{ProviderID: "3", Title: "", Year: &year},
		{ProviderID: "4", Title: "", Year: &year},
	}
	if duplicates := annotateDuplicates(records); duplicates != 1 {
		t.Fatalf("duplicate count = %d, want 1", duplicates)
	}
}

func TestRecordOpenAccessSerializesTriState(t *testing.T) {
	open, closed := true, false
	for _, tc := range []struct {
		name   string
		record Record
		want   string
	}{
		{"unknown", Record{ProviderID: "1", Title: "Unknown"}, `"open_access":null`},
		{"open", Record{ProviderID: "2", Title: "Open", OpenAccess: &open}, `"open_access":true`},
		{"closed", Record{ProviderID: "3", Title: "Closed", OpenAccess: &closed}, `"open_access":false`},
	} {
		raw, err := json.Marshal(tc.record)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !strings.Contains(string(raw), tc.want) {
			t.Errorf("%s marshaled as %s, want substring %s", tc.name, raw, tc.want)
		}
	}
}

func TestPlanClampsCapsAndSkipsUnavailableProviders(t *testing.T) {
	available := testProvider("open", Capabilities{MaxPageSize: 50, MaxRecords: 900})
	available.descriptor.Credential = "present"
	disabled := testProvider("closed", Capabilities{MaxPageSize: 100, MaxRecords: 900})
	disabled.descriptor.Available = false
	disabled.descriptor.DisabledReason = "no credentials"
	engine := testEngine(available, disabled)

	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 300, PageSize: 120})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Legs) != 2 {
		t.Fatalf("legs = %d, want 2", len(plan.Legs))
	}
	if plan.Legs[0].Skipped || plan.Legs[0].Cap != 300 || plan.Legs[0].CapSource != "request" || plan.Legs[0].PageSize != 50 {
		t.Fatalf("unexpected available leg: %+v", plan.Legs[0])
	}
	if !plan.Legs[1].Skipped || plan.Legs[1].SkipReason != "no credentials" {
		t.Fatalf("unexpected disabled leg: %+v", plan.Legs[1])
	}
	if plan.Digest == "" || plan.QueryText != testQuery().Boolean() {
		t.Fatalf("plan missing deterministic content: %+v", plan)
	}
	repeated, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 300, PageSize: 120})
	if err != nil || repeated.Digest != plan.Digest {
		t.Fatalf("plan digest is not deterministic: %q %q %v", plan.Digest, repeated.Digest, err)
	}
}

func TestPlanUsesProviderAndEngineCeilings(t *testing.T) {
	small := testProvider("small", Capabilities{MaxPageSize: 100, MaxRecords: 40})
	engine := testEngine(small)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Legs[0].Cap != 40 || plan.Legs[0].CapSource != "provider_ceiling" {
		t.Fatalf("provider ceiling not applied: %+v", plan.Legs[0])
	}
	engine.GlobalCeiling = 10
	plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Legs[0].Cap != 10 || plan.Legs[0].CapSource != "engine_ceiling" {
		t.Fatalf("engine ceiling not applied: %+v", plan.Legs[0])
	}
}

func TestPlanRejectsUnknownProviderAndMissingRegistry(t *testing.T) {
	engine := testEngine(testProvider("known", Capabilities{MaxPageSize: 100, MaxRecords: 1000}))
	if _, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Providers: []string{"other"}}); err == nil {
		t.Fatal("expected unknown provider refusal")
	}
	var invalid *Invalid
	if _, err := NewEngine(NewRegistry()).Plan(Request{Purpose: PurposeHarvest, Query: testQuery()}); !errors.As(err, &invalid) {
		t.Fatalf("expected invalid plan for an empty registry, got %v", err)
	}
}

func TestRunPagesRecordsAndCapsAtTheRequestedLimit(t *testing.T) {
	from, to := 2020, 2020
	provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "1", Title: "First", DOI: "10.1/one", Year: &from},
			{ProviderID: "2", Title: "Second", DOI: "10.1/two", Year: &to},
		}, HasMore: true, Next: Cursor{Token: "p2"}, Total: intPointer(3)},
		Batch{Records: []Record{
			{ProviderID: "3", Title: "Third", DOI: "10.1/three", Year: &from},
		}, Total: intPointer(3)},
	)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 2, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if result.Status != RunPartial {
		t.Fatalf("capped run status = %q, want partial", result.Status)
	}
	if len(result.Records) != 2 || result.Legs[0].Fetched != 2 || result.Legs[0].Status != LegCapped {
		t.Fatalf("cap not enforced: %+v", result)
	}
	if result.Legs[0].ReportedTotal == nil || *result.Legs[0].ReportedTotal != 3 {
		t.Fatalf("reported total missing: %+v", result.Legs[0])
	}
	if len(provider.calls) != 1 {
		t.Fatalf("fetch calls = %d, want 1 after reaching the cap", len(provider.calls))
	}
}

func TestRunPagesUntilAProviderIsExhausted(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "One"}, {ProviderID: "2", Title: "Two"}}, HasMore: true, Next: Cursor{Offset: 2}, Total: intPointer(3)},
		Batch{Records: []Record{{ProviderID: "3", Title: "Three"}}, Total: intPointer(3)},
	)
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2})
	result := engine.Run(context.Background(), plan)
	if result.Status != RunSucceeded || len(result.Records) != 3 || result.Legs[0].Status != LegComplete {
		t.Fatalf("unexpected run: %+v", result)
	}
	if len(provider.calls) != 2 || provider.calls[1] != (Cursor{Offset: 2}) {
		t.Fatalf("unexpected cursors: %+v", provider.calls)
	}
}

func TestRunDropsRepeatedProviderIdentifiersAndAnnotationsCrossProviderDuplicates(t *testing.T) {
	year := 2021
	first := testProvider("alpha", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "a1", Title: "Shared study", DOI: "10.1/shared", Year: &year},
			{ProviderID: "a2", Title: "Alpha only", Year: &year},
		}, Total: intPointer(2)},
	)
	second := testProvider("beta", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "b1", Title: "Shared study", DOI: "https://doi.org/10.1/SHARED", Year: &year},
			{ProviderID: "", Title: "No identity"},
		}, Total: intPointer(2)},
	)
	engine := testEngine(first, second)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if result.Status != RunSucceeded {
		t.Fatalf("status = %q", result.Status)
	}
	if len(result.Records) != 3 {
		t.Fatalf("records = %d, want 3", len(result.Records))
	}
	if !result.Records[2].Duplicate || result.Records[2].DuplicateOf != "alpha:a1" || result.DuplicateCount != 1 {
		t.Fatalf("duplicate not annotated: %+v", result.Records)
	}
	found := false
	for _, note := range result.Legs[1].Notes {
		if note == "dropped a record without a stable provider identifier" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing dropped-record note: %+v", result.Legs[1].Notes)
	}
}

func TestRunKeepsSuccessfulRecordsWhenAnotherLegFails(t *testing.T) {
	good := testProvider("good", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "g1", Title: "Kept"}}, Total: intPointer(1)},
	)
	bad := testProvider("bad", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	bad.errors = []error{&ProviderError{Provider: "bad", Code: CodeAuth, Message: "no key"}}
	engine := testEngine(good, bad)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if result.Status != RunPartial || len(result.Records) != 1 {
		t.Fatalf("partial result lost records: %+v", result)
	}
	if result.Legs[1].Status != LegFailed || result.Legs[1].Error == nil || result.Legs[1].Error.Code != CodeAuth {
		t.Fatalf("failure not recorded: %+v", result.Legs[1])
	}
}

func TestRunRetriesTemporaryFailuresOnly(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "Eventually"}}, Total: intPointer(1)},
	)
	provider.errors = []error{
		&ProviderError{Provider: "open", Code: CodeTemporary, Message: "try again", Retryable: true},
		nil,
	}
	provider.batches = []Batch{{}, provider.batches[0]}
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if result.Status != RunSucceeded || result.Legs[0].Fetched != 1 {
		t.Fatalf("temporary failure was not retried: %+v", result)
	}

	refused := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	refused.errors = []error{&ProviderError{Provider: "open", Code: CodeAuth, Message: "denied"}}
	engine = testEngine(refused)
	plan, _ = engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result = engine.Run(context.Background(), plan)
	if result.Status != RunFailed || len(refused.calls) != 1 {
		t.Fatalf("non-retryable failure retried or misreported: %+v", result)
	}
}

func TestNewEngineOptionsConfigureFields(t *testing.T) {
	registry := testEngine().Registry
	plain := NewEngine(registry)
	if plain.Concurrency != 0 || plain.Attempts != 0 || plain.GlobalCeiling != 0 || plain.RetryDelay != nil {
		t.Fatalf("defaults changed: %+v", plain)
	}
	delay := func(attempt int) time.Duration { return time.Duration(attempt) * time.Second }
	configured := NewEngine(registry,
		WithConcurrency(2),
		WithAttempts(3),
		WithGlobalCeiling(42),
		WithRetryDelay(delay),
		nil, // a nil option is ignored
	)
	if configured.Concurrency != 2 || configured.Attempts != 3 || configured.GlobalCeiling != 42 {
		t.Fatalf("options not applied: %+v", configured)
	}
	if configured.RetryDelay == nil || configured.RetryDelay(2) != 2*time.Second {
		t.Fatal("retry delay option not applied")
	}
	if NewEngine(registry, WithRetryDelay(nil)).RetryDelay != nil {
		t.Fatal("nil retry delay must keep the default (nil) behavior")
	}
}

func TestEngineResolvesKnownItemsThroughOptionalResolvers(t *testing.T) {
	fake := NewFake(Record{ProviderID: "known-id", DOI: "10.1/one", Title: "Known"})
	fake.Key = "fake"
	if caps := fake.Describe().Capabilities; !caps.ResolveByDOI || !caps.ResolveByID {
		t.Fatalf("fake resolver capabilities = %+v, want both set", caps)
	}
	engine := testEngine(fake)
	record, err := engine.Resolve(context.Background(), "fake", Identifier{DOI: "https://doi.org/10.1/ONE"})
	if err != nil || record.DOI != "10.1/one" || record.Title != "Known" {
		t.Fatalf("resolve = %+v %v", record, err)
	}
	record, err = engine.Resolve(context.Background(), "fake", Identifier{ProviderID: "known-id"})
	if err != nil || record.ProviderID != "known-id" || record.Title != "Known" {
		t.Fatalf("resolve by provider id = %+v %v", record, err)
	}
	plain := testProvider("plain", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	plain.descriptor.Key = "plain"
	if _, err := testEngine(plain).Resolve(context.Background(), "plain", Identifier{DOI: "10.1/one"}); err == nil {
		t.Fatal("provider without resolver support accepted a lookup")
	}
}

func TestEngineResolveGatesBySuppliedIdentifier(t *testing.T) {
	record := Record{ProviderID: "id-1", DOI: "10.1/one", Title: "Known"}
	cases := []struct {
		name    string
		caps    Capabilities
		id      Identifier
		wantErr bool
	}{
		{name: "id-only provider serves provider id", caps: Capabilities{ResolveByID: true}, id: Identifier{ProviderID: "id-1"}},
		{name: "id-only provider refuses DOI", caps: Capabilities{ResolveByID: true}, id: Identifier{DOI: "10.1/one"}, wantErr: true},
		{name: "id-only provider serves both identifiers via id", caps: Capabilities{ResolveByID: true}, id: Identifier{DOI: "10.1/other", ProviderID: "id-1"}},
		{name: "doi-only provider serves DOI", caps: Capabilities{ResolveByDOI: true}, id: Identifier{DOI: "10.1/one"}},
		{name: "doi-only provider refuses provider id", caps: Capabilities{ResolveByDOI: true}, id: Identifier{ProviderID: "id-1"}, wantErr: true},
		{name: "doi-only provider serves both identifiers via DOI", caps: Capabilities{ResolveByDOI: true}, id: Identifier{DOI: "10.1/one", ProviderID: "no-match"}},
		{name: "both-capability provider serves provider id", caps: Capabilities{ResolveByDOI: true, ResolveByID: true}, id: Identifier{ProviderID: "id-1"}},
		{name: "resolver without resolve capabilities refuses DOI", caps: Capabilities{}, id: Identifier{DOI: "10.1/one"}, wantErr: true},
		{name: "resolver without resolve capabilities refuses provider id", caps: Capabilities{}, id: Identifier{ProviderID: "id-1"}, wantErr: true},
		{name: "empty identifier refused", caps: Capabilities{ResolveByDOI: true, ResolveByID: true}, id: Identifier{}, wantErr: true},
		{name: "blank DOI refused", caps: Capabilities{ResolveByDOI: true, ResolveByID: true}, id: Identifier{DOI: " https://doi.org/ "}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := NewFake(record)
			fake.Capabilities = tc.caps
			_, err := testEngine(fake).Resolve(context.Background(), "fake", tc.id)
			if tc.wantErr {
				var failure *ProviderError
				if !errors.As(err, &failure) || failure.Code != CodeBadRequest {
					t.Fatalf("resolve error = %+v, want bad_request gate refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve refused a lookup the adapter can serve: %v", err)
			}
		})
	}
}

func TestRunHonoursCancellation(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "Never fetched"}}, Total: intPointer(1)},
	)
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := engine.Run(ctx, plan)
	if result.Status != RunCancelled || result.Legs[0].Status != LegCancelled {
		t.Fatalf("cancellation not recorded: %+v", result)
	}
}

func TestRunHonoursContextCancellationAtPageBoundaries(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 1, MaxRecords: 100})
	provider.translate = func(query Query) (TranslatedQuery, error) {
		return TranslatedQuery{Provider: "open", Query: query.Boolean()}, nil
	}
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 2, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := engine.Run(ctx, plan)
	if result.Status != RunCancelled {
		t.Fatalf("status = %q, want cancelled", result.Status)
	}
}

func TestDefaultKeysLeaveOptInProvidersForExplicitRequests(t *testing.T) {
	open := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	optIn := testProvider("opt", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	optIn.descriptor.OptIn = true
	registry := NewRegistry(open, optIn)
	if keys := registry.Keys(); len(keys) != 2 {
		t.Fatalf("registered keys = %v", keys)
	}
	if keys := registry.DefaultKeys(); len(keys) != 1 || keys[0] != "open" {
		t.Fatalf("default keys = %v", keys)
	}
	engine := testEngine(open, optIn)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery()})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Legs) != 1 || plan.Legs[0].Provider != "open" {
		t.Fatalf("implicit plan included an opt-in provider: %+v", plan.Legs)
	}
	plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Providers: []string{"opt"}})
	if err != nil || len(plan.Legs) != 1 || plan.Legs[0].Provider != "opt" {
		t.Fatalf("explicit selection failed: %+v %v", plan.Legs, err)
	}
}

func TestRunDoesNotClaimCompletionWhenAPageIsEmptyButMoreRemain(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 2, MaxRecords: 100},
		Batch{HasMore: true, Next: Cursor{Offset: 30}, Warnings: []string{"the scan was bounded"}},
		Batch{Records: []Record{{ProviderID: "1", Title: "Later"}}, Total: intPointer(1)},
	)
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if result.Status != RunPartial || result.Legs[0].Status != LegCapped {
		t.Fatalf("empty page with more pages was claimed complete: %+v", result)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("fetch calls = %d, want an honest stop after the empty page", len(provider.calls))
	}
	notes := result.Legs[0].Notes
	if len(notes) == 0 || !strings.Contains(notes[len(notes)-1], "ended capped rather than complete") {
		t.Fatalf("notes = %+v", notes)
	}
}

func budgetRecords(prefix string, count int) []Record {
	records := make([]Record, count)
	for i := range records {
		records[i] = Record{
			ProviderID: fmt.Sprintf("%s-%d", prefix, i+1),
			Title:      fmt.Sprintf("%s record %d", prefix, i+1),
		}
	}
	return records
}

func TestPlanRejectsInvalidTotalLimit(t *testing.T) {
	engine := testEngine(testProvider("open", Capabilities{MaxPageSize: 100, MaxRecords: 1000}))
	for _, totalLimit := range []int{-1, 1_000_001} {
		_, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), TotalLimit: totalLimit})
		var invalid *Invalid
		if !errors.As(err, &invalid) || invalid.Field != "total_limit" {
			t.Fatalf("TotalLimit %d error = %v, want Invalid(total_limit)", totalLimit, err)
		}
	}
	for _, totalLimit := range []int{0, 1, 1_000_000} {
		plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), TotalLimit: totalLimit})
		if err != nil {
			t.Fatalf("TotalLimit %d refused: %v", totalLimit, err)
		}
		if plan.TotalLimit != totalLimit {
			t.Fatalf("plan TotalLimit = %d, want %d", plan.TotalLimit, totalLimit)
		}
	}
}

func TestRunEnforcesTotalLimitExactlySingleProvider(t *testing.T) {
	fake := NewFake(budgetRecords("one", 10)...)
	engine := testEngine(fake)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 3, TotalLimit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if plan.TotalLimit != 4 {
		t.Fatalf("plan TotalLimit = %d, want 4", plan.TotalLimit)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 4 || result.Legs[0].Fetched != 4 {
		t.Fatalf("accepted = %d (leg fetched %d), want exactly 4", len(result.Records), result.Legs[0].Fetched)
	}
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
}

func TestRunEnforcesTotalLimitExactlyAcrossConcurrentProviders(t *testing.T) {
	alpha := NewFake(budgetRecords("alpha", 10)...)
	alpha.Key = "alpha"
	beta := NewFake(budgetRecords("beta", 10)...)
	beta.Key = "beta"
	engine := testEngine(alpha, beta) // default concurrency
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, PageSize: 3, TotalLimit: 7})
	if err != nil {
		t.Fatal(err)
	}
	// The split across legs is scheduling-dependent; the total is not.
	for run := 0; run < 10; run++ {
		result := engine.Run(context.Background(), plan)
		if len(result.Records) != 7 {
			t.Fatalf("run %d: accepted = %d, want exactly 7", run, len(result.Records))
		}
		if !result.BudgetExhausted {
			t.Fatalf("run %d: BudgetExhausted = false, want true", run)
		}
		if result.Status != RunPartial {
			t.Fatalf("run %d: status = %q, want partial", run, result.Status)
		}
		fetched := 0
		for _, leg := range result.Legs {
			fetched += leg.Fetched
		}
		if fetched != 7 {
			t.Fatalf("run %d: leg fetched total = %d, want 7", run, fetched)
		}
	}
}

func TestRunLegCapAloneDoesNotSetBudgetExhausted(t *testing.T) {
	fake := NewFake(budgetRecords("legcap", 10)...)
	engine := testEngine(fake)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 2, PageSize: 2, TotalLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 2 || result.Legs[0].Status != LegCapped {
		t.Fatalf("leg cap not enforced alone: %+v", result)
	}
	if result.BudgetExhausted {
		t.Fatalf("BudgetExhausted set by a leg cap alone: %+v", result)
	}
	for _, note := range result.Legs[0].Notes {
		if strings.Contains(note, "run record budget exhausted") {
			t.Fatalf("leg-cap stop mislabeled as budget exhaustion: %+v", result.Legs[0].Notes)
		}
	}
}

// cancelOnFetchProvider cancels the run context from inside Fetch, while the
// leg's page reservation is outstanding, and reports the context error.
type cancelOnFetchProvider struct {
	descriptor Descriptor
	cancel     context.CancelFunc
}

func (p *cancelOnFetchProvider) Describe() Descriptor { return p.descriptor }

func (p *cancelOnFetchProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{Provider: p.descriptor.Key, Query: query.Boolean()}, nil
}

func (p *cancelOnFetchProvider) Fetch(ctx context.Context, _ TranslatedQuery, _ Cursor, _ int) (Batch, error) {
	p.cancel()
	return Batch{}, ctx.Err()
}

func TestRunCancellationWithOutstandingReservationReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := &cancelOnFetchProvider{
		cancel: cancel,
		descriptor: Descriptor{
			Key: "open", Label: "open", Version: "test-v1", Available: true,
			Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
			Credential: "not_required", Capabilities: Capabilities{MaxPageSize: 10, MaxRecords: 100},
		},
	}
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10, TotalLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	// Cancellation lands during the first fetch, with its reservation
	// outstanding; the run must release it and return (test completion
	// proves there is no hang).
	result := engine.Run(ctx, plan)
	if result.Status != RunCancelled || result.Legs[0].Status != LegCancelled {
		t.Fatalf("cancellation not recorded: %+v", result)
	}
	if len(result.Records) != 0 || result.BudgetExhausted {
		t.Fatalf("cancelled run accepted records or claimed exhaustion: %+v", result)
	}
}
