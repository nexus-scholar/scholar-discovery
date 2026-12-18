[Scholar Discovery](README.md) / Getting started

# Your first search

Start with a small offline search. Then preview the same question across real sources without spending an API request.

## Try the sample

With Go 1.27.5 or a compatible newer version, run this from the repository root:

```sh
go run ./examples/runner
```

Look for these lines:

```text
result status=partial duplicates=0 records=3
leg fake-good status=complete fetched=3 cap=20
leg fake-broken status=failed fetched=0 cap=20 error=provider_error: simulated provider failure
```

The sample deliberately makes one source fail. You still have three records. A **leg** is one source's part of the search. The failed leg tells you which source needs another attempt.

## Install in your own project

```sh
mkdir literature
cd literature
go mod init example.org/literature
go get github.com/nexus-scholar/scholar-discovery
```

Save this as `main.go`. It previews a search for reviews published from 2020 onward.

```go
package main

import (
    "context"
    "flag"
    "fmt"
    "log"
    "time"

    "github.com/nexus-scholar/scholar-discovery/discovery"
    "github.com/nexus-scholar/scholar-discovery/providers"
)

func main() {
    run := flag.Bool("run", false, "send the search to the selected sources")
    flag.Parse()
    engine := discovery.NewEngine(providers.New(providers.Config{Live: true}))
    from := 2020
    req := discovery.Request{
        Providers: []string{"openalex", "crossref"},
        Query: discovery.Query{
            Concepts: []discovery.Concept{
                {Terms: []string{"drone", "UAV"}},
                {Terms: []string{"weed detection", "weed mapping"}},
            },
            FromYear: &from,
            Types: []string{discovery.TypeReview},
        },
        Limit: 10, TotalLimit: 20,
    }
    plan, err := engine.Plan(req)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(plan.QueryText)
    for _, leg := range plan.Legs {
        q := leg.Translated
        fmt.Printf("%s: cap=%d applied=%v unapplied=%v notes=%v skip=%s\n",
            leg.Provider, leg.Cap, q.Applied, q.Unapplied, q.Notes, leg.SkipReason)
    }
    if !*run {
        return
    }
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    result := engine.Run(ctx, plan)
    fmt.Println(result.Status, "records:", len(result.Records), "budget exhausted:", result.BudgetExhausted)
    for _, leg := range result.Legs {
        fmt.Println(leg.Provider, leg.Status, leg.Fetched, leg.Notes, leg.Error)
    }
    for _, r := range result.Records {
        fmt.Printf("%s:%s %s %s\n", r.Provider, r.ProviderID, r.Title, r.URL)
    }
}
```

### Preview

```sh
go run .
```

`Live: true` enables the sources for planning. `Plan` makes no network requests. The first line shows the concepts:

```text
(drone OR UAV) AND ("weed detection" OR "weed mapping")
```

Read the lines below it for the date and type filters. OpenAlex can request reviews. Crossref searches free text and lists `types` under `unapplied`. If you need reviews only, select `openalex` alone and add `Strict: true` to the request. If you want wider coverage, keep both and check publication types when screening.

### Retrieve papers

Check [credentials and pacing](configuration.md) before using live sources. To send the request:

```sh
go run . -run
```

With both sources selected, the program accepts up to 20 records. A `partial` result can simply mean a source had more than ten matches. Look at each leg before deciding whether to collect more.

**Next:** [Build a query →](queries.md)
