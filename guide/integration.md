[Scholar Discovery](README.md) / Applications and agents

# Test a search offline

Use `discovery.NewFake` to exercise your application without credentials. It returns the records you supply in order. Use it to test handling of results; it does not evaluate topic relevance.

## Reproduce a duplicate

Save as `main.go` in a Go project with Scholar Discovery installed. The same DOI appears in two forms.

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/nexus-scholar/scholar-discovery/discovery"
)

func main() {
    a := discovery.NewFake(discovery.Record{
        ProviderID: "1", Title: "Weed mapping", DOI: "10.0000/demo",
    })
    b := discovery.NewFake(discovery.Record{
        ProviderID: "2", Title: "Weed mapping", DOI: "https://doi.org/10.0000/DEMO",
    })
    a.Key, b.Key = "alpha", "beta"
    engine := discovery.NewEngine(discovery.NewRegistry(a, b))
    plan, err := engine.Plan(discovery.Request{
        Query: discovery.Query{
            Concepts: []discovery.Concept{{Terms: []string{"weed mapping"}}},
        },
    })
    if err != nil {
        log.Fatal(err)
    }
    result := engine.Run(context.Background(), plan)
    fmt.Println(result.Status, len(result.Records), result.DuplicateCount)
    for _, r := range result.Records {
        if r.Duplicate {
            fmt.Println(r.Provider, "matches", r.DuplicateOf)
        }
    }
}
```

Expected output:

```text
succeeded 2 1
beta matches alpha:1
```

## Exercise recovery paths

| Change before planning | Check |
| --- | --- |
| Set `b.Available = false` and `b.Disabled = "offline"` | The plan explains why beta is skipped. |
| Set `b.Err = &discovery.ProviderError{Code: discovery.CodeAuth, Message: "access denied"}` | Alpha's record survives a partial run. |
| Request `Languages: []string{"en"}` with `Strict: true` | The fake reports the filter unapplied; planning fails. |
| Give `b.Gate` an unclosed channel and pass a short context deadline | The program returns after cancellation. |
| Supply `CitationPages` by direction | Check edges, paging, warnings and stop conditions without live calls. |

## Add your own collection

Implement `discovery.Provider` for an institutional index. Register it with `registry.Register(source)` before planning. Keep the registry stable through execution: `Run` sends stored translations to the provider registered under each key at execution time.

Configure the engine before sharing it. Concurrent searches can use an unchanged engine, provided your adapters, credential lookups and retry functions are safe to call concurrently. Progress callbacks are serialized within one run; separate runs may call the same function simultaneously.

1. `Describe() discovery.Descriptor` supplies a unique key, availability, supported purposes, limits and capabilities. Set `OptIn` for explicit selection. Reusing a key replaces the previous source in its original position.
2. `Translate(discovery.Query) (discovery.TranslatedQuery, error)` builds deterministic parameters offline. Report unsupported dimensions in `Unapplied` and explain changes in `Notes`. Strict planning relies on these disclosures.
3. `Fetch(context.Context, discovery.TranslatedQuery, discovery.Cursor, int) (discovery.Batch, error)` executes the translation. Respect cancellation, bound responses, supply stable IDs and advance `Next` whenever `HasMore` is true. Omit unknown totals.

For identifier lookup, implement `discovery.Resolver` and declare supported identifiers. For citation reads, implement `discovery.CitationProvider` and declare each supported direction. Return safe `ProviderError` messages without raw responses, URLs or keys.

Direct calls to custom `Fetch` and `CitationPage` implementations bypass engine ingestion. Apply `r.Metadata = discovery.SanitizeMetadata(r.Metadata)` and validate the remaining fields before retaining records.

Test the adapter against a local HTTP server. Compare outgoing parameters with the plan, check the second page, and simulate missing fields, repeated cursors and throttling. Use separate fixtures for unsupported filters and empty searches.

**[Return to documentation →](README.md)**
