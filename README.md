# Scholar Discovery

A Go library for planning and executing searches across scholarly metadata providers. Extracted from Nexus Scholar; this is an early-stage API and may change.

Built-in adapters: OpenAlex, Crossref, Semantic Scholar, arXiv, PubMed and bioRxiv. Provider coverage and supported filters vary. bioRxiv is opt-in when selecting providers.

## Direction and specifications

- [Vision and design principles](docs/VISION.md)
- [Proposed v1 specification](docs/V1-SPEC.md)
- [Roadmap and future ideas](docs/ROADMAP.md)

These documents describe plans, not a claim that all features are already implemented.

Contributors and maintainers: see [CONTRIBUTING.md](CONTRIBUTING.md) for the lightweight development and release workflow. Agent instructions live in [AGENTS.md](AGENTS.md).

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

`Run` blocks until completion; `RunWithProgress` additionally reports accepted records per page. Callbacks run synchronously and are serialized across providers. Use a context for cancellation or timeouts. Applications own durable jobs and persistence. For a runnable program instead of this snippet, see [`examples/runner`](examples/runner/main.go): it runs offline by default and demonstrates planning, progress and partial failure; pass `-live` to query real providers.

Each progress callback carries a `discovery.Progress` whose `Event` is `discovery.ProgressPage` (the only event emitted today — there are no lifecycle events), whose `Provider` and cumulative `Fetched` identify the leg that produced the page. Events for one provider arrive in page order; across providers they interleave in completion order under the engine's concurrency bound, with no other ordering promised. Callbacks are serialized and synchronous and block their leg until they return, so keep them prompt. Streamed records have `Duplicate=false` at callback time because duplicate annotation runs only when the run completes — the final `Result.Records` is authoritative for duplicate flags. Cancelling the context stops legs and the final `Result` and its legs report the cancelled status.

`Request.Limit` caps accepted records per provider leg (subject to provider and engine ceilings); `Request.TotalLimit` additionally caps accepted records across the whole run, reserved exactly before each page fetch so concurrent legs never exceed it. Zero (the default) means no run cap. When the run cap stops a leg, the leg ends capped with a "run record budget exhausted; leg stopped" note and `Result.BudgetExhausted` is true; a leg that merely hits its own cap does not set it.

Configure the engine's concurrency, retry attempts, retry delay and record ceiling using its fields, or at construction with `discovery.NewEngine` options such as `discovery.WithConcurrency`. Configure HTTP clients, credentials, contact email, per-provider request intervals, an overall request `Timeout`, and per-provider base-URL overrides (`BaseURLs`) through `providers.Config`. Rate limiting is local to the configured clients and does not coordinate across processes. Respect each provider's terms and published limits.

Retries are bounded: the engine re-attempts a failed page fetch only when the typed error is marked retryable (providers mark rate-limit, temporary server and network failures), up to the configured attempts (2 by default). Each wait is the larger of the engine's backoff (`RetryDelay`, default attempt×250ms) and any provider `Retry-After` hint, capped at 30 seconds per wait; cancelling the context interrupts the wait. Built-in providers surface the hint from HTTP error responses on `ProviderError.RetryAfter`, serialized as `retry_after_ms` (integer milliseconds, omitted when absent); a malformed, negative or past header is ignored. Rate-limit errors reported inside a successful response body carry no header hint and fall back to the engine backoff alone.

For PubMed, `providers.Config.PubMedAPIKey` supplies an NCBI API-key lookup sent as `api_key` on ESearch/EFetch (3 requests per second keyless, 10 per second with a key); the default pacing stays at the keyless 333ms interval unless overridden via `Intervals`. NCBI expects the `tool` and contact email sent with E-utilities requests to be registered, so applications using `pubmed.Config` directly should set `Tool` (default `NexusScholar`) and `ContactEmail` to their registered values.

Register custom implementations of `discovery.Provider` with `discovery.NewRegistry` or `Registry.Register`. Optional provider capabilities include identifier resolution and citation retrieval. `discovery.NewFake` provides an offline provider for tests.

## Provider credentials and budgets

- **OpenAlex:** without an API key, requests share a $0.10/day budget across the caller's IP address — too small for production use. A free key gets its own $1/day budget and can be created programmatically via `POST https://api.openalex.org/api-keys`. Set a key lookup through `providers.Config.OpenAlexAPIKey`; the OpenAlex descriptor reports `Credential: "present"` with a key and `"keyless_shared_budget"` without one.
- **Semantic Scholar:** a key is strongly recommended — the shared keyless pool throttles requests with HTTP 429 responses. Set a key lookup through `providers.Config.SemanticScholarAPIKey`.

See [Provider capabilities, credentials, and limitations](docs/PROVIDERS.md) for the per-provider capability matrix, credential model, request pacing, and translation disclosures.

## Crossref cursor paging

Since August 2026 Crossref requires every cursor follow-up request to resend all original parameters, returns a different `next-cursor` per page, and rejects cursors combined with `issued`/`published` sorting. The Crossref adapter rebuilds its full parameter set (`query`, `filter`, `rows`, `select`, and configured `mailto`) on every fetch, follows each page's `next-cursor`, and never sends a sort, so no caller change is needed.

## Current limitations

The API retains the original purpose categories and query/validation limits. Progress reports accepted pages, not durable checkpoints or every lifecycle event; final duplicate annotations are computed when the run completes. Normalized fields and matching policies are not yet generally extensible. Search plans report unsupported filters but do not enforce a strict mode. Persistence, job queues, and cross-process rate limiting are application responsibilities.

## License

MIT; see [LICENSE.md](LICENSE.md).
