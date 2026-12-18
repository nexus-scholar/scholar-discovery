# Scholar Discovery

Search scholarly sources from Go. Preview how each source interprets your question, retrieve records, and see where coverage ends.

**[Documentation](guide/README.md)** · [Quickstart](guide/start.md) · [Research workflows](guide/workflows.md) · [Agent guide](guide/agents.md)

Built-in adapters: OpenAlex, Crossref, Semantic Scholar, arXiv, PubMed and bioRxiv. Provider coverage and supported filters vary. bioRxiv is opt-in when selecting providers.

## Install

```sh
go get github.com/nexus-scholar/scholar-discovery
```

## Search

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers"
)

func main() {
	registry := providers.New(providers.Config{Live: true})
	engine := discovery.NewEngine(registry)
	plan, err := engine.Plan(discovery.Request{
		Purpose: discovery.PurposeExploratory,
		Providers: []string{"crossref"},
		Query: discovery.Query{Concepts: []discovery.Concept{
			{Terms: []string{"machine learning", "agriculture"}},
		}},
		Limit: 20,
	})
	if err != nil {
		log.Fatal(err)
	}
	// Inspect plan.Legs for translated queries and unsupported filters.
	result := engine.RunWithProgress(context.Background(), plan, func(p discovery.Progress) {
		fmt.Printf("%s %s: %d fetched\n", p.Event, p.Provider, p.Fetched)
	})
	// Inspect result.Status and result.Legs for partial failures.
	fmt.Printf("%s: %d records\n", result.Status, len(result.Records))
}
```

`Run` blocks until completion. `RunWithProgress` also reports groups of accepted records. Try [`examples/runner`](examples/runner/main.go) offline for planning, progress and partial failure; pass `-live` to query real providers.

One source response can produce several `page` events. `Fetched` is cumulative per source. Keep callbacks short: they run synchronously and serially within a run. Use the [final result](guide/results.md) for status and duplicate flags.

Without a caller deadline or an explicit `WithMaxRuntime`, the engine sets a ten-minute search deadline. Engine expiry caps unfinished legs; caller cancellation or deadline expiry cancels them. See [timeouts and retries](guide/configuration.md#timeouts-and-retries).

Configure the engine's concurrency, retry attempts, retry delay and record ceiling using its fields, or at construction with `discovery.NewEngine` options such as `discovery.WithConcurrency`. Configure HTTP clients, credentials, contact email, per-provider request intervals, an overall request `Timeout`, and per-provider base-URL overrides (`BaseURLs`) through `providers.Config`. Rate limiting is local to the configured clients and does not coordinate across processes. Respect each provider's terms and published limits.

Retries are bounded: the engine re-attempts a failed page fetch only when the typed error is marked retryable (providers mark rate-limit, temporary server and network failures), up to the configured attempts (2 by default). Each wait is the larger of the engine's backoff (`RetryDelay`, default attempt×250ms) and any provider `Retry-After` hint, capped at 30 seconds per wait; cancelling the context interrupts the wait. Built-in providers surface the hint from HTTP error responses on `ProviderError.RetryAfter`, serialized as `retry_after_ms` (integer milliseconds, omitted when absent); a malformed, negative or past header is ignored. Rate-limit errors reported inside a successful response body carry no header hint and fall back to the engine backoff alone.

For PubMed, `providers.Config.PubMedAPIKey` supplies an NCBI API-key lookup sent as `api_key` on ESearch/EFetch (3 requests per second keyless, 10 per second with a key); the default pacing stays at the keyless 333ms interval unless overridden via `Intervals`. NCBI expects the `tool` and contact email sent with E-utilities requests to be registered, so applications using `pubmed.Config` directly should set `Tool` (default `NexusScholar`) and `ContactEmail` to their registered values.

Register custom implementations of `discovery.Provider` with `discovery.NewRegistry` or `Registry.Register`. Optional provider capabilities include identifier resolution and citation retrieval. `discovery.NewFake` provides an offline provider for tests.

## Provider credentials and budgets

- **OpenAlex:** without an API key, requests share a $0.10/day budget across the caller's IP address — too small for production use. A free key gets its own $1/day budget and can be created programmatically via `POST https://api.openalex.org/api-keys`. Set a key lookup through `providers.Config.OpenAlexAPIKey`; the OpenAlex descriptor reports `Credential: "present"` with a key and `"keyless_shared_budget"` without one.
- **Semantic Scholar:** a key is strongly recommended — the shared keyless pool throttles requests with HTTP 429 responses. Set a key lookup through `providers.Config.SemanticScholarAPIKey`.

See [Choosing sources](guide/sources.md) and [Configuration](guide/configuration.md) for filter support, credentials and request pacing.

## Crossref cursor paging

Crossref resends the original search parameters with each page's cursor. You can request `relevance` or `most_cited`. Crossref rejects publication-date sorting with cursors, so `newest` appears as unapplied.

## Search controls

Use `Request.Strict` to [check requested filters during planning](guide/queries.md#checking-a-plan). Inspect skipped sources and translation notes separately. `Limit` applies per source and `TotalLimit` applies across the run. See [Reading results](guide/results.md) for stopping reasons and duplicate handling.

## Contributor resources

[Contributing](CONTRIBUTING.md) · [Design and maintenance](docs/README.md) · [Repository instructions](AGENTS.md)

## License

MIT; see [LICENSE.md](LICENSE.md).
