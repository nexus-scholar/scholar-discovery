//go:build live

// Opt-in live conformance suite (issue #35).
//
// This file is excluded from the default build by the "live" build tag and
// additionally requires SCHOLAR_LIVE_TESTS=1, so neither `go test ./...` nor
// `go test -tags live ./...` without the environment variable can call a real
// provider API. The default test suite and CI remain fully offline.
//
// Run it explicitly, for example:
//
//	# PowerShell
//	$env:SCHOLAR_LIVE_TESTS = "1"
//	go test -tags live -run TestLiveConformance -v ./providers/
//
//	# POSIX shells
//	SCHOLAR_LIVE_TESTS=1 go test -tags live -run TestLiveConformance -v ./providers/
//
// Credentials are read through the existing func() string lookups, never
// logged: OPENALEX_API_KEY, SEMANTIC_SCHOLAR_API_KEY and PUBMED_API_KEY are
// optional (all providers are exercised keyless where their adapter allows
// it), and SCHOLAR_CONTACT_EMAIL (or SCHOLAR_EMAIL, as in the guide) is
// used for Crossref mailto / PubMed contact parameters when set. Default per-provider pacing intervals from
// New apply; every network subtest has a 60s context timeout.
//
// Budget is deliberately small: per provider one search capped at 3 records,
// one resolve, and (plan-only, no network) one types/sort disclosure check;
// plus one 5-record citation page each for OpenAlex (backward) and Semantic
// Scholar (forward). Keyless runtime is expected to stay under ~2 minutes.
//
// Flake policy: rate_limited and auth_required errors skip the affected
// subtest with the reason (quota/auth must never fail the suite), while
// not_found on a known identifier and every other error (including
// invalid_response) fail, so upstream drift is visible instead of hidden.
// The types/sort check asserts only that each requested dimension is
// disclosed as Applied or Unapplied and logs the actual disclosure.
//
// Behaviors pinned here were written against the upstreams as observed in
// December 2026; when an upstream changes, update this file (not the
// expectations silently) and note the date in the change description.
package providers

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

// Known identifiers used across subtests. The PLOS ONE DOI is a stable,
// widely indexed open-access article present in OpenAlex, Crossref,
// Semantic Scholar and PubMed; the bioRxiv DOI and arXiv ID are stable
// preprints in their own archives.
const (
	liveKnownDOI     = "10.1371/journal.pone.0266781"
	liveBioRxivDOI   = "10.1101/2024.01.16.575895"
	liveArxivID      = "1706.03762"
	liveSubtestLimit = 60 * time.Second
)

func TestLiveConformance(t *testing.T) {
	if os.Getenv("SCHOLAR_LIVE_TESTS") != "1" {
		t.Skip("live conformance tests are opt-in: set SCHOLAR_LIVE_TESTS=1 and run with -tags live")
	}
	registry := New(Config{
		Live:                  true,
		OpenAlexAPIKey:        liveEnvLookup("OPENALEX_API_KEY"),
		SemanticScholarAPIKey: liveEnvLookup("SEMANTIC_SCHOLAR_API_KEY"),
		PubMedAPIKey:          liveEnvLookup("PUBMED_API_KEY"),
		ContactEmail:          liveContactEmail(),
		Timeout:               20 * time.Second,
	})
	engine := discovery.NewEngine(registry)

	cases := []struct {
		key     string
		resolve discovery.Identifier
	}{
		{key: "openalex", resolve: discovery.Identifier{DOI: liveKnownDOI}},
		{key: "crossref", resolve: discovery.Identifier{DOI: liveKnownDOI}},
		{key: "semanticscholar", resolve: discovery.Identifier{DOI: liveKnownDOI}},
		{key: "arxiv", resolve: discovery.Identifier{ProviderID: liveArxivID}},
		{key: "pubmed", resolve: discovery.Identifier{DOI: liveKnownDOI}},
		{key: "biorxiv", resolve: discovery.Identifier{DOI: liveBioRxivDOI}},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			t.Run("search", func(t *testing.T) {
				liveSearch(t, engine, tc.key)
			})
			t.Run("types_sort_disclosure", func(t *testing.T) {
				liveTypesSortDisclosure(t, engine, tc.key)
			})
			t.Run("resolve", func(t *testing.T) {
				liveResolve(t, engine, tc.key, tc.resolve)
			})
		})
	}

	t.Run("citations", func(t *testing.T) {
		t.Run("openalex_backward", func(t *testing.T) {
			liveCitation(t, engine, "openalex", discovery.DirectionBackward)
		})
		t.Run("semanticscholar_forward", func(t *testing.T) {
			liveCitation(t, engine, "semanticscholar", discovery.DirectionForward)
		})
	})
}

func liveSearch(t *testing.T, engine *discovery.Engine, key string) {
	t.Helper()
	query := discovery.Query{
		Concepts: []discovery.Concept{{Terms: []string{"machine learning"}}},
		Types:    []string{"article"},
	}
	if key == "biorxiv" {
		// bioRxiv has no search index: Fetch scans a date window and
		// filters locally, starting at the 2013 archive start when the
		// window is unbounded. A recent window keeps this subtest small
		// and polite while still exercising the real local filter.
		fromYear, toYear := 2024, 2026
		query.FromYear = &fromYear
		query.ToYear = &toYear
	}
	plan, err := engine.Plan(discovery.Request{
		Purpose:   discovery.PurposeExploratory,
		Providers: []string{key},
		Query:     query,
		Limit:     3,
	})
	if err != nil {
		t.Fatalf("plan %s search: %v", key, err)
	}
	if len(plan.Legs) != 1 {
		t.Fatalf("plan %s search: got %d legs, want 1", key, len(plan.Legs))
	}
	if plan.Legs[0].Skipped {
		t.Fatalf("plan %s search: leg skipped unexpectedly: %s", key, plan.Legs[0].SkipReason)
	}
	liveAssertTranslated(t, key, plan.Legs[0].Translated)

	ctx := liveContext(t)
	result := engine.Run(ctx, plan)
	if len(result.Legs) != 1 {
		t.Fatalf("%s search: got %d leg results, want 1 (status %s)", key, len(result.Legs), result.Status)
	}
	leg := result.Legs[0]
	t.Logf("%s search: status=%s leg_status=%s fetched=%d records=%d reported_total=%v applied=%v unapplied=%v notes=%v",
		key, result.Status, leg.Status, leg.Fetched, len(result.Records), liveTotal(leg.ReportedTotal),
		leg.Translated.Applied, leg.Translated.Unapplied, leg.Notes)
	if leg.Error != nil {
		// Never returns: skips on rate_limited/auth_required, fails otherwise.
		liveFailOrSkip(t, key, leg.Error)
	}
	if result.Status != discovery.RunSucceeded && result.Status != discovery.RunPartial {
		t.Fatalf("%s search: run status = %q (leg %q, notes %v), want succeeded or partial", key, result.Status, leg.Status, leg.Notes)
	}
	liveAssertTranslated(t, key, leg.Translated)
	if len(result.Records) == 0 {
		t.Fatalf("%s search: no records returned (status %s, leg %s, notes %v)", key, result.Status, leg.Status, leg.Notes)
	}
	for _, record := range result.Records {
		if strings.TrimSpace(record.ProviderID) == "" {
			t.Fatalf("%s search: record without a provider ID: %+v", key, record)
		}
	}
}

func liveTypesSortDisclosure(t *testing.T, engine *discovery.Engine, key string) {
	t.Helper()
	// Plan-only check: no network call. Each requested dimension must be
	// disclosed as applied or unapplied; the actual disclosure is logged so
	// upstream/adapter drift is visible without brittle exact matching.
	plan, err := engine.Plan(discovery.Request{
		Purpose:   discovery.PurposeExploratory,
		Providers: []string{key},
		Query: discovery.Query{
			Concepts: []discovery.Concept{{Terms: []string{"machine learning"}}},
			Types:    []string{"article"},
			Sort:     "newest",
		},
		Limit: 3,
	})
	if err != nil {
		t.Fatalf("plan %s types/sort: %v", key, err)
	}
	if len(plan.Legs) != 1 {
		t.Fatalf("plan %s types/sort: got %d legs, want 1", key, len(plan.Legs))
	}
	leg := plan.Legs[0]
	if leg.Skipped {
		t.Fatalf("plan %s types/sort: leg skipped unexpectedly: %s", key, leg.SkipReason)
	}
	t.Logf("%s types/sort disclosure: applied=%v unapplied=%v notes=%v", key, leg.Translated.Applied, leg.Translated.Unapplied, leg.Translated.Notes)
	for _, dimension := range []string{"types", "sort"} {
		if !liveContains(leg.Translated.Applied, dimension) && !liveContains(leg.Translated.Unapplied, dimension) {
			t.Errorf("%s types/sort: dimension %q is neither Applied nor Unapplied (applied=%v unapplied=%v)", key, dimension, leg.Translated.Applied, leg.Translated.Unapplied)
		}
	}
}

func liveResolve(t *testing.T, engine *discovery.Engine, key string, id discovery.Identifier) {
	t.Helper()
	ctx := liveContext(t)
	record, err := engine.Resolve(ctx, key, id)
	if err != nil {
		liveFailOrSkip(t, key, err) // never returns
	}
	if strings.TrimSpace(record.Title) == "" {
		t.Fatalf("%s resolve %+v: empty title in record %+v", key, id, record)
	}
	t.Logf("%s resolve: provider_id=%s doi=%s title=%q", key, record.ProviderID, record.DOI, record.Title)
}

func liveCitation(t *testing.T, engine *discovery.Engine, key, direction string) {
	t.Helper()
	request := discovery.CitationRequest{
		Seed:      discovery.Identifier{DOI: liveKnownDOI},
		Direction: direction,
	}
	legs, err := engine.PlanCitations(request, []string{key})
	if err != nil {
		t.Fatalf("plan %s %s citations: %v", key, direction, err)
	}
	if len(legs) != 1 {
		t.Fatalf("plan %s %s citations: got %d legs, want 1", key, direction, len(legs))
	}
	if legs[0].Skipped {
		t.Fatalf("plan %s %s citations: leg skipped unexpectedly: %s", key, direction, legs[0].SkipReason)
	}
	provider, ok := engine.Registry.Provider(key)
	if !ok {
		t.Fatalf("%s citations: provider not registered", key)
	}
	reader, ok := discovery.CitationSupport(provider, direction)
	if !ok {
		t.Fatalf("%s citations: CitationSupport reports no %s adapter", key, direction)
	}

	ctx := liveContext(t)
	batch, err := reader.CitationPage(ctx, request, discovery.Cursor{}, 5)
	if err != nil {
		liveFailOrSkip(t, key, err) // never returns
	}
	t.Logf("%s %s citations: records=%d edges=%d total=%v has_more=%v bounded=%v capped=%v warnings=%v",
		key, direction, len(batch.Records), len(batch.Edges), liveTotal(batch.Total), batch.HasMore, batch.Bounded, batch.Capped, batch.Warnings)
	if batch.Total != nil && *batch.Total == 0 {
		// Handled explicitly: a provider reporting total 0 for the seed
		// is not drift by itself.
		t.Logf("%s %s citations: provider reported total 0; empty page accepted", key, direction)
		return
	}
	if len(batch.Records) == 0 {
		t.Fatalf("%s %s citations: no records (total=%v edges=%d warnings=%v)", key, direction, liveTotal(batch.Total), len(batch.Edges), batch.Warnings)
	}
}

func liveEnvLookup(name string) func() string {
	return func() string { return os.Getenv(name) }
}

func liveContactEmail() func() string {
	// SCHOLAR_CONTACT_EMAIL is preferred; SCHOLAR_EMAIL is accepted too so
	// the name documented in guide/configuration.md works here as well.
	for _, name := range []string{"SCHOLAR_CONTACT_EMAIL", "SCHOLAR_EMAIL"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return liveEnvLookup(name)
		}
	}
	return nil
}

func liveContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), liveSubtestLimit)
	t.Cleanup(cancel)
	return ctx
}

func liveAssertTranslated(t *testing.T, key string, translated discovery.TranslatedQuery) {
	t.Helper()
	if strings.TrimSpace(translated.Query) == "" && len(translated.Params) == 0 {
		t.Fatalf("%s: translated query is empty (provider=%q query=%q params=%v)", key, translated.Provider, translated.Query, translated.Params)
	}
}

// liveFailOrSkip applies the suite flake policy and never returns:
// rate_limited/auth_required skip the subtest, not_found on a known
// identifier and every other error fail as a drift signal.
func liveFailOrSkip(t *testing.T, key string, err error) {
	t.Helper()
	failure := discovery.AsProviderError(key, err)
	var typed *discovery.ProviderError
	if errors.As(err, &typed) {
		failure = typed
	}
	switch failure.Code {
	case discovery.CodeRateLimited, discovery.CodeAuth:
		t.Skipf("live %s unavailable due to throttling/auth (code=%s status=%d): %v", key, failure.Code, failure.Status, err)
	case discovery.CodeNotFound:
		t.Fatalf("live %s reported not_found for a known identifier (possible upstream drift): %v", key, err)
	default:
		t.Fatalf("live %s failed (code=%s status=%d): %v", key, failure.Code, failure.Status, err)
	}
}

func liveContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func liveTotal(total *int) any {
	if total == nil {
		return nil
	}
	return *total
}
