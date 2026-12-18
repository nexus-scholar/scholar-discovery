package discovery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func freezeTestEngine() *Engine {
	return NewEngine(NewRegistry(NewFake(Record{ProviderID: "1", Title: "One"})))
}

func freezeTestPlan(t *testing.T) (Plan, *Engine) {
	t.Helper()
	engine := freezeTestEngine()
	plan, err := engine.Plan(Request{
		Purpose: PurposeExploratory,
		Query:   Query{Concepts: []Concept{{Terms: []string{"science"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan, engine
}

func TestPlanStampsSchemaVersionAndDigestCoversIt(t *testing.T) {
	plan, engine := freezeTestPlan(t)
	if plan.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", plan.SchemaVersion)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"schema_version":1`) {
		t.Fatalf("marshaled plan = %s, want schema_version 1", raw)
	}
	if plan.ComputedDigest() != plan.Digest {
		t.Fatalf("ComputedDigest = %q, want stored Digest %q", plan.ComputedDigest(), plan.Digest)
	}
	// Tampering with schema_version changes the digest, in both directions.
	for _, version := range []int{0, 2} {
		tampered := plan
		tampered.SchemaVersion = version
		if tampered.ComputedDigest() == plan.Digest {
			t.Fatalf("schema_version %d did not change the digest", version)
		}
	}
	// A marshaled Result carries the same version on its nested Plan.
	var roundTripped Plan
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if roundTripped.SchemaVersion != 1 || roundTripped.Digest != plan.Digest || roundTripped.ComputedDigest() != plan.Digest {
		t.Fatalf("round-tripped plan = %+v, want stable schema_version and digest", roundTripped)
	}
	result := engine.Run(context.Background(), roundTripped)
	if result.Plan.SchemaVersion != 1 || len(result.Records) != 1 {
		t.Fatalf("run of round-tripped plan = status %s records %d plan %+v", result.Status, len(result.Records), result.Plan)
	}
	resultRaw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resultRaw), `"schema_version":1`) {
		t.Fatalf("marshaled result = %s, want nested plan schema_version 1", resultRaw)
	}
}

func TestLegacyPlanWithoutSchemaVersionLoadsAndRuns(t *testing.T) {
	plan, engine := freezeTestPlan(t)
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	// Strip schema_version to simulate a pre-freeze persisted plan.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "schema_version")
	legacyRaw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var legacy Plan
	if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.SchemaVersion != 0 {
		t.Fatalf("legacy SchemaVersion = %d, want 0 (absent field)", legacy.SchemaVersion)
	}
	// Documented freeze behavior: a legacy plan's stored digest is
	// unverifiable, because the freeze digest serializes
	// schema_version (0 here) where pre-freeze digests had no field.
	if legacy.ComputedDigest() == legacy.Digest {
		t.Fatal("legacy plan digest unexpectedly verified against the freeze digest")
	}
	// Revalidation passes legacy plans regardless of digest: it still runs.
	result := engine.Run(context.Background(), legacy)
	if result.Status != RunSucceeded || len(result.Records) != 1 {
		t.Fatalf("legacy run = status %q records %d, want succeeded with 1 record", result.Status, len(result.Records))
	}
	if result.Plan.SchemaVersion != 0 {
		t.Fatalf("legacy result SchemaVersion = %d, want 0 preserved", result.Plan.SchemaVersion)
	}
}

func TestFutureSchemaVersionPlanDoesNotRun(t *testing.T) {
	plan, engine := freezeTestPlan(t)
	plan.SchemaVersion = 999
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 0 {
		t.Fatalf("future-version run fetched records: %+v", result.Records)
	}
	if result.Status != RunFailed {
		t.Fatalf("run status = %q, want failed (all legs refused)", result.Status)
	}
	if len(result.Legs) != 1 || result.Legs[0].Status != LegSkipped || !strings.Contains(result.Plan.Legs[0].SkipReason, "schema_version 999") {
		t.Fatalf("legs = %+v (plan legs %+v), want one skipped leg naming schema_version 999", result.Legs, result.Plan.Legs)
	}
}

func TestInvalidJSONTagsAndLegacyDecode(t *testing.T) {
	raw, err := json.Marshal(Invalid{Field: "providers", Message: "no providers"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"field":"providers"`) || !strings.Contains(string(raw), `"message":"no providers"`) {
		t.Fatalf("marshaled Invalid = %s, want snake_case field/message keys", raw)
	}
	if strings.Contains(string(raw), `"Field":`) || strings.Contains(string(raw), `"Message":`) {
		t.Fatalf("marshaled Invalid = %s, want no capitalized keys", raw)
	}
	// Pre-tag payloads used the Go field names; case-insensitive
	// matching still decodes them.
	var legacy Invalid
	if err := json.Unmarshal([]byte(`{"Field":"providers","Message":"no providers"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Field != "providers" || legacy.Message != "no providers" {
		t.Fatalf("legacy Invalid = %#v", legacy)
	}
}

func TestZeroValueRegistryRegisterAndNilRegistryReads(t *testing.T) {
	registry := &Registry{}
	registry.Register(NewFake(Record{ProviderID: "1", Title: "One"}))
	if got := registry.Keys(); len(got) != 1 || got[0] != "fake" {
		t.Fatalf("zero-value registry Keys = %v, want [fake]", got)
	}
	if _, ok := registry.Provider("fake"); !ok {
		t.Fatal("zero-value registry did not retain the registered provider")
	}

	var nilRegistry *Registry
	nilRegistry.Register(NewFake()) // no panic, no-op
	if _, ok := nilRegistry.Provider("fake"); ok {
		t.Fatal("nil registry reported a provider")
	}
	if len(nilRegistry.Keys()) != 0 || len(nilRegistry.DefaultKeys()) != 0 || len(nilRegistry.Descriptors()) != 0 {
		t.Fatal("nil registry reads must be empty, not panics")
	}
}

func TestRunWithNilEngineOrNilRegistryFailsWithoutPanic(t *testing.T) {
	plan, _ := freezeTestPlan(t)
	ctx := context.Background()

	var nilEngine *Engine
	if _, err := nilEngine.Plan(Request{Query: testQuery()}); err == nil {
		t.Fatal("nil engine Plan unexpectedly succeeded")
	}
	if got := nilEngine.Providers(); len(got) != 0 {
		t.Fatalf("nil engine Providers = %v, want empty", got)
	}
	cases := []struct {
		name   string
		engine *Engine
	}{
		{"nil engine", nilEngine},
		{"nil registry", NewEngine(nil)},
		{"zero registry", NewEngine(&Registry{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := tc.engine.Run(ctx, plan)
			if result.Status != RunFailed {
				t.Fatalf("Run status = %q, want failed (legs %+v)", result.Status, result.Legs)
			}
			if len(result.Legs) != 1 || result.Legs[0].Status != LegSkipped {
				t.Fatalf("Run legs = %+v, want one skipped leg", result.Legs)
			}
			calls := 0
			progressed := tc.engine.RunWithProgress(ctx, plan, func(Progress) { calls++ })
			if progressed.Status != RunFailed || calls != 0 {
				t.Fatalf("RunWithProgress = status %q calls %d, want failed with no callbacks", progressed.Status, calls)
			}
		})
	}
}
