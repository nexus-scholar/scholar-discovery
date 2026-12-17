// Command runner demonstrates planning, progress reporting and partial
// failure for scholar-discovery without Nexus or Laravel.
//
// Without flags it runs fully offline against two deterministic fake
// providers: one returns records and the other always fails, so the output
// shows a partial run where the surviving leg's records are still printed.
//
// With -live it queries the built-in providers instead. API keys are read
// from the OPENALEX_API_KEY, SEMANTIC_SCHOLAR_API_KEY and PUBMED_API_KEY
// environment variables (unset means keyless access where supported); no
// credentials are hardcoded and no network call happens by default.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers"
)

func main() {
	live := flag.Bool("live", false, "query live providers instead of the offline fakes")
	query := flag.String("query", "machine learning agriculture", "space-separated search terms (combined with OR)")
	limit := flag.Int("limit", 20, "maximum records per provider leg")
	timeout := flag.Duration("timeout", 30*time.Second, "overall context timeout in -live mode")
	flag.Parse()

	ctx := context.Background()
	cancel := context.CancelFunc(func() {})
	var registry *discovery.Registry
	var providerKeys []string
	mode := "offline (fake providers)"
	if *live {
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		registry = providers.New(providers.Config{
			Live:                  true,
			OpenAlexAPIKey:        envLookup("OPENALEX_API_KEY"),
			SemanticScholarAPIKey: envLookup("SEMANTIC_SCHOLAR_API_KEY"),
			PubMedAPIKey:          envLookup("PUBMED_API_KEY"),
			Timeout:               20 * time.Second,
		})
		mode = "live"
	} else {
		good := discovery.NewFake(
			discovery.Record{ProviderID: "fixture-1", Title: "Machine learning for crop yield prediction", DOI: "10.0000/example.1", Authors: []string{"Ada Example"}},
			discovery.Record{ProviderID: "fixture-2", Title: "Remote sensing for irrigation scheduling", DOI: "10.0000/example.2", Authors: []string{"Ben Example"}},
			discovery.Record{ProviderID: "fixture-3", Title: "Soil moisture estimation from satellite imagery", DOI: "10.0000/example.3", Authors: []string{"Cam Example"}},
		)
		good.Key = "fake-good"
		broken := discovery.NewFake()
		broken.Key = "fake-broken"
		broken.Err = &discovery.ProviderError{Provider: broken.Key, Code: discovery.CodeProvider, Message: "simulated provider failure"}
		registry = discovery.NewRegistry(good, broken)
		providerKeys = []string{good.Key, broken.Key}
	}
	defer cancel()

	fromYear := 2020
	engine := discovery.NewEngine(registry)
	plan, err := engine.Plan(discovery.Request{
		Purpose:   discovery.PurposeExploratory,
		Providers: providerKeys, // nil in live mode: every default provider
		Query: discovery.Query{
			Concepts:   []discovery.Concept{{Terms: strings.Fields(*query)}},
			FromYear:   &fromYear,
			Languages:  []string{"en"},
			OpenAccess: true,
		},
		Limit: *limit,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("mode: %s\nquery: %s\n", mode, plan.QueryText)
	for _, leg := range plan.Legs {
		fmt.Printf("plan provider=%s cap=%d (%s) applied=%v unapplied=%v\n",
			leg.Provider, leg.Cap, leg.CapSource, leg.Translated.Applied, leg.Translated.Unapplied)
		if leg.Skipped {
			fmt.Printf("  skipped: %s\n", leg.SkipReason)
		}
		for _, note := range leg.Translated.Notes {
			fmt.Printf("  note: %s\n", note)
		}
	}

	result := engine.RunWithProgress(ctx, plan, func(p discovery.Progress) {
		fmt.Printf("progress provider=%s +%d fetched=%d\n", p.Provider, len(p.Records), p.Fetched)
	})

	fmt.Printf("result status=%s duplicates=%d records=%d\n", result.Status, result.DuplicateCount, len(result.Records))
	if result.Error != "" {
		fmt.Printf("result error: %s\n", result.Error)
	}
	for _, leg := range result.Legs {
		fmt.Printf("leg %s status=%s fetched=%d cap=%d", leg.Provider, leg.Status, leg.Fetched, leg.Cap)
		if leg.Error != nil {
			fmt.Printf(" error=%s: %s", leg.Error.Code, leg.Error.Message)
		}
		fmt.Println()
	}
	for _, record := range result.Records {
		fmt.Printf("record provider=%s id=%s title=%q doi=%s duplicate=%t\n",
			record.Provider, record.ProviderID, record.Title, record.DOI, record.Duplicate)
	}
}

// envLookup adapts an environment variable to the func() string credential
// lookups providers.Config expects, so keys stay out of source code.
func envLookup(name string) func() string {
	return func() string { return os.Getenv(name) }
}
