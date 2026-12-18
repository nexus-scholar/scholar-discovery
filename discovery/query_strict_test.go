package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func strictTestProvider(key string, unapplied ...string) *scriptedProvider {
	provider := testProvider(key, Capabilities{MaxPageSize: 10, MaxRecords: 100})
	provider.translate = func(query Query) (TranslatedQuery, error) {
		return TranslatedQuery{
			Provider:  key,
			Query:     query.Boolean(),
			Unapplied: append([]string(nil), unapplied...),
		}, nil
	}
	return provider
}

func strictTestQuery() Query {
	return Query{Concepts: []Concept{{Terms: []string{"weed"}}}}
}

func assertInvalidField(t *testing.T, err error, field string) {
	t.Helper()
	var failure *Invalid
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want Invalid field %q", err, field)
	}
	if failure.Field != field {
		t.Fatalf("invalid field = %q, want %q (error %v)", failure.Field, field, err)
	}
}

func TestQueryTypesAndSortNormalizeAndValidate(t *testing.T) {
	query := strictTestQuery()
	query.Types = []string{" Article ", "BOOK", "article", " preprint ", ""}
	query.Sort = " MOST_CITED "

	normalized := query.Normalize()
	if want := []string{"article", "book", "preprint"}; !reflect.DeepEqual(normalized.Types, want) {
		t.Fatalf("normalized types = %v, want %v", normalized.Types, want)
	}
	if normalized.Sort != "most_cited" {
		t.Fatalf("normalized sort = %q, want most_cited", normalized.Sort)
	}
	if query.Types[0] != " Article " || query.Sort != " MOST_CITED " {
		t.Fatalf("normalize mutated its input: %+v", query)
	}
	if got, want := normalized.Boolean(), query.Boolean(); got != want {
		t.Fatalf("boolean text with types/sort = %q, want concepts only %q", got, want)
	}

	for _, sort := range []string{"", "relevance", "newest", "most_cited", "NEWEST"} {
		candidate := strictTestQuery()
		candidate.Sort = sort
		if err := candidate.Validate(); err != nil {
			t.Errorf("sort %q rejected: %v", sort, err)
		}
	}
	for _, publicationType := range []string{"article", "book", "dataset", "dissertation", "preprint", "review", "Article"} {
		candidate := strictTestQuery()
		candidate.Types = []string{publicationType}
		if err := candidate.Validate(); err != nil {
			t.Errorf("type %q rejected: %v", publicationType, err)
		}
	}

	invalidType := strictTestQuery()
	invalidType.Types = []string{"article", "journal"}
	err := invalidType.Validate()
	assertInvalidField(t, err, "query.types[1]")
	if want := "query.types[1]: use article, book, dataset, dissertation, preprint or review"; err.Error() != want {
		t.Fatalf("invalid type error = %q, want %q", err.Error(), want)
	}

	blankType := strictTestQuery()
	blankType.Types = []string{" "}
	assertInvalidField(t, blankType.Validate(), "query.types[0]")

	invalidSort := strictTestQuery()
	invalidSort.Sort = "oldest"
	err = invalidSort.Validate()
	assertInvalidField(t, err, "query.sort")
	if want := "query.sort: use relevance, newest or most_cited"; err.Error() != want {
		t.Fatalf("invalid sort error = %q, want %q", err.Error(), want)
	}
}

func TestQueryTypesSortAndRequestStrictPurposeJSONTags(t *testing.T) {
	raw, err := json.Marshal(Query{Concepts: []Concept{{Terms: []string{"weed"}}}, Types: []string{"article"}, Sort: "newest"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"types":["article"]`, `"sort":"newest"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("query JSON %s missing %s", raw, want)
		}
	}

	raw, err = json.Marshal(strictTestQuery())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"types"`) || strings.Contains(string(raw), `"sort"`) {
		t.Errorf("empty types/sort should be omitted from query JSON: %s", raw)
	}

	raw, err = json.Marshal(Request{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"purpose"`) || strings.Contains(string(raw), `"strict"`) {
		t.Errorf("empty purpose/strict=false should be omitted from request JSON: %s", raw)
	}

	raw, err = json.Marshal(Request{Purpose: PurposeHarvest, Strict: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"purpose":"harvest"`, `"strict":true`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("request JSON %s missing %s", raw, want)
		}
	}
}

func TestStrictPlanRefusesEachRequestedDimension(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*Query)
		unapplied []string
		want      string
	}{
		{"from_year", func(q *Query) { q.FromYear = intPointer(2015) }, []string{"from_year"}, "strict: unapplied requested dimensions: scripted: from_year"},
		{"to_year", func(q *Query) { q.ToYear = intPointer(2024) }, []string{"to_year"}, "strict: unapplied requested dimensions: scripted: to_year"},
		{"year_range", func(q *Query) { q.FromYear = intPointer(2015) }, []string{"year_range"}, "strict: unapplied requested dimensions: scripted: year_range"},
		{"languages", func(q *Query) { q.Languages = []string{"en"} }, []string{"languages"}, "strict: unapplied requested dimensions: scripted: languages"},
		{"open_access", func(q *Query) { q.OpenAccess = true }, []string{"open_access"}, "strict: unapplied requested dimensions: scripted: open_access"},
		{"types", func(q *Query) { q.Types = []string{"article"} }, []string{"types"}, "strict: unapplied requested dimensions: scripted: types"},
		{"sort", func(q *Query) { q.Sort = "newest" }, []string{"sort"}, "strict: unapplied requested dimensions: scripted: sort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query := strictTestQuery()
			tc.mutate(&query)
			engine := testEngine(strictTestProvider("scripted", tc.unapplied...))

			plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"scripted"}, Query: query, Strict: true})
			assertInvalidField(t, err, "strict")
			if err.Error() != tc.want {
				t.Fatalf("strict error = %q, want %q", err.Error(), tc.want)
			}
			if len(plan.Legs) != 1 || plan.Legs[0].Skipped || plan.Digest == "" {
				t.Fatalf("strict refusal should return the populated plan: %+v", plan)
			}
			if !reflect.DeepEqual(plan.Legs[0].Translated.Unapplied, tc.unapplied) {
				t.Fatalf("plan leg unapplied = %v, want %v", plan.Legs[0].Translated.Unapplied, tc.unapplied)
			}

			// Best-effort (the default) preserves today's behavior.
			plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"scripted"}, Query: query})
			if err != nil || len(plan.Legs) != 1 || plan.Legs[0].Skipped {
				t.Fatalf("non-strict plan = %+v, %v; want a usable plan", plan, err)
			}
		})
	}
}

func TestStrictPlanErrorIsDeterministicInLegAndTriggerOrder(t *testing.T) {
	alpha := strictTestProvider("alpha", "sort", "types", "types", "boolean_operators")
	beta := strictTestProvider("beta", "languages")
	engine := testEngine(alpha, beta)
	query := strictTestQuery()
	query.Languages = []string{"en"}
	query.Types = []string{"article"}
	query.Sort = "newest"

	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"alpha", "beta"}, Query: query, Strict: true})
	assertInvalidField(t, err, "strict")
	if want := "strict: unapplied requested dimensions: alpha: types, sort; beta: languages"; err.Error() != want {
		t.Fatalf("strict error = %q, want %q", err.Error(), want)
	}
	if len(plan.Legs) != 2 {
		t.Fatalf("legs = %d, want 2", len(plan.Legs))
	}
}

func TestStrictPlanIgnoresStructuralUnappliedAndUnrequestedDimensions(t *testing.T) {
	query := strictTestQuery()
	query.Languages = []string{"en"}
	query.Types = []string{"article"}
	query.Sort = "newest"

	structural := strictTestProvider("structural", "boolean_operators", "fielded_search")
	plan, err := testEngine(structural).Plan(Request{
		Purpose: PurposeHarvest, Providers: []string{"structural"}, Query: query, Strict: true,
	})
	if err != nil || len(plan.Legs) != 1 || plan.Legs[0].Skipped {
		t.Fatalf("structural unapplied triggered strict refusal: %+v, %v", plan, err)
	}

	// Dimensions the query did not request cannot trigger refusal, and a
	// relevance sort is the default no-op (consistent with the fake provider).
	unrequested := strictTestProvider("unrequested", "types")
	plain := strictTestQuery()
	plan, err = testEngine(unrequested).Plan(Request{
		Purpose: PurposeHarvest, Providers: []string{"unrequested"}, Query: plain, Strict: true,
	})
	if err != nil {
		t.Fatalf("unrequested types triggered strict refusal: %+v, %v", plan, err)
	}

	relevance := strictTestProvider("relevance", "sort")
	relevanceQuery := strictTestQuery()
	relevanceQuery.Sort = "relevance"
	plan, err = testEngine(relevance).Plan(Request{
		Purpose: PurposeHarvest, Providers: []string{"relevance"}, Query: relevanceQuery, Strict: true,
	})
	if err != nil {
		t.Fatalf("relevance sort triggered strict refusal: %+v, %v", plan, err)
	}
}

func TestStrictPlanExemptsSkippedLegs(t *testing.T) {
	query := strictTestQuery()
	query.Types = []string{"article"}
	query.Sort = "newest"

	unavailable := strictTestProvider("unavailable", "types", "sort")
	unavailable.descriptor.Available = false
	unavailable.descriptor.DisabledReason = "no credentials"
	plan, err := testEngine(unavailable).Plan(Request{
		Purpose: PurposeHarvest, Providers: []string{"unavailable"}, Query: query, Strict: true,
	})
	if err != nil || len(plan.Legs) != 1 || !plan.Legs[0].Skipped {
		t.Fatalf("skipped unavailable leg triggered strict refusal: %+v, %v", plan, err)
	}

	purposeSkipped := strictTestProvider("purpose-skipped", "types", "sort")
	purposeSkipped.descriptor.Purposes = []string{PurposeHarvest}
	plan, err = testEngine(purposeSkipped).Plan(Request{
		Purpose: PurposeRecall, Providers: []string{"purpose-skipped"}, Query: query, Strict: true,
	})
	if err != nil || len(plan.Legs) != 1 || !plan.Legs[0].Skipped {
		t.Fatalf("skipped purpose leg triggered strict refusal: %+v, %v", plan, err)
	}
}

func TestPlanOptionalPurpose(t *testing.T) {
	provider := testProvider("harvest-only", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "1", Title: "Kept"}}, Total: intPointer(1)},
	)
	provider.descriptor.Purposes = []string{PurposeHarvest}
	engine := testEngine(provider)

	plan, err := engine.Plan(Request{Query: testQuery()})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Purpose != "" {
		t.Fatalf("plan purpose = %q, want empty as passed", plan.Purpose)
	}
	if len(plan.Legs) != 1 || plan.Legs[0].Skipped {
		t.Fatalf("empty purpose should not gate the harvest-only provider: %+v", plan.Legs)
	}
	result := engine.Run(context.Background(), plan)
	if result.Status != RunSucceeded || len(result.Records) != 1 {
		t.Fatalf("empty-purpose run = %+v, want one record from the provider", result)
	}

	plan, err = engine.Plan(Request{Purpose: PurposeRecall, Query: testQuery()})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Legs) != 1 || !plan.Legs[0].Skipped || plan.Legs[0].SkipReason != "provider does not support recall requests" {
		t.Fatalf("non-empty purpose gating changed: %+v", plan.Legs)
	}

	plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery()})
	if err != nil || len(plan.Legs) != 1 || plan.Legs[0].Skipped {
		t.Fatalf("harvest plan = %+v, %v; want a running leg", plan, err)
	}

	_, err = engine.Plan(Request{Purpose: "bogus", Query: testQuery()})
	assertInvalidField(t, err, "purpose")
}

func TestFakeReportsTypesSortAndLanguages(t *testing.T) {
	fake := NewFake()
	query := strictTestQuery()
	query.Languages = []string{"en"}
	query.Types = []string{"article"}
	query.Sort = "newest"

	translated, err := fake.Translate(query)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"languages", "types", "sort"}; !reflect.DeepEqual(translated.Unapplied, want) {
		t.Fatalf("fake unapplied = %v, want %v", translated.Unapplied, want)
	}
	joinedNotes := strings.Join(translated.Notes, "\n")
	for _, want := range []string{"requested languages", "requested types", "requested sort order"} {
		if !strings.Contains(joinedNotes, want) {
			t.Errorf("fake notes %q missing %q", joinedNotes, want)
		}
	}

	for _, sort := range []string{"", "relevance"} {
		candidate := strictTestQuery()
		candidate.Sort = sort
		translated, err = fake.Translate(candidate)
		if err != nil {
			t.Fatal(err)
		}
		if contains(translated.Unapplied, "sort") {
			t.Errorf("sort %q reported unapplied by fake: %v", sort, translated.Unapplied)
		}
		if contains(translated.Unapplied, "types") {
			t.Errorf("unrequested types reported by fake: %v", translated.Unapplied)
		}
	}

	candidate := strictTestQuery()
	candidate.Sort = "Newest"
	translated, err = fake.Translate(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(translated.Unapplied, "sort") {
		t.Fatalf("unnormalized newest sort not reported by fake: %v", translated.Unapplied)
	}
}

func TestStrictPlanWithFakeReportsTypesAndSort(t *testing.T) {
	engine := testEngine(NewFake(Record{ProviderID: "1", Title: "One"}))
	query := strictTestQuery()
	query.Types = []string{"article"}
	query.Sort = "newest"

	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"fake"}, Query: query, Strict: true})
	assertInvalidField(t, err, "strict")
	if want := "strict: unapplied requested dimensions: fake: types, sort"; err.Error() != want {
		t.Fatalf("strict error = %q, want %q", err.Error(), want)
	}
	if len(plan.Legs) != 1 || plan.Legs[0].Skipped {
		t.Fatalf("strict refusal should return the populated fake leg: %+v", plan.Legs)
	}

	plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"fake"}, Query: query})
	if err != nil || len(plan.Legs) != 1 || plan.Legs[0].Skipped {
		t.Fatalf("non-strict fake plan = %+v, %v; want a usable plan", plan, err)
	}

	query.Sort = "relevance"
	query.Types = nil
	plan, err = engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"fake"}, Query: query, Strict: true})
	if err != nil {
		t.Fatalf("relevance-only strict fake plan refused: %+v, %v", plan, err)
	}
}
