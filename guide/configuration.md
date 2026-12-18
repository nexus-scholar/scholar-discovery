[Scholar Discovery](README.md) / Configuration

# Configure live access

Use `providers.New` to give each source its own HTTP client and request interval. `Live` defaults to `false`, so disabled sources appear as skipped legs. Use `discovery.NewFake` for [offline searches](integration.md).

## Credentials

In the quickstart, import `os` and replace the engine setup with:

```go
registry := providers.New(providers.Config{
    Live: true,
    OpenAlexAPIKey: func() string { return os.Getenv("OPENALEX_API_KEY") },
    SemanticScholarAPIKey: func() string { return os.Getenv("SEMANTIC_SCHOLAR_API_KEY") },
    PubMedAPIKey: func() string { return os.Getenv("PUBMED_API_KEY") },
    PubMedTool: os.Getenv("PUBMED_TOOL"),
    ContactEmail: func() string { return os.Getenv("SCHOLAR_EMAIL") },
    Timeout: 15 * time.Second,
})
engine := discovery.NewEngine(registry,
    discovery.WithConcurrency(2),
    discovery.WithAttempts(2),
    discovery.WithGlobalCeiling(500),
)
```

These environment variable names are choices in the example. Supply registered tool and contact details for NCBI. Crossref also receives the contact email when configured. Keep secrets out of queries, plans, prompts and logs.

| Source | Default spacing | Access guidance |
| --- | --- | --- |
| OpenAlex | 250 ms | Use a key for repeated searches. `keyless_shared_budget` means callers on the same IP share a budget. |
| Crossref | 250 ms | Supply a contact email. |
| Semantic Scholar | 1 s | A key helps avoid throttling in the public pool. |
| arXiv | 3 s | Allow time for local year filtering. |
| PubMed | 333 ms | A key leaves the default interval unchanged. A page usually needs two calls. |
| bioRxiv | 333 ms | A single fetch may scan 30 pages of 30 entries. |

`Intervals` overrides spacing by provider key. Zero disables local pacing for that source. Reuse the registry and coordinate quotas across processes yourself. Check source terms before changing intervals or redistributing records.

`HTTPClient` supplies a client copied per source. A positive `Timeout` overrides its timeout; without a supplied client the default is 20 seconds per HTTP request. Use `BaseURLs` only for trusted endpoints such as local test servers, since requests may carry credentials.

## Setting limits

Suppose you want at most 60 records from each source and at most 100 altogether:

```go
req.Limit = 60
req.TotalLimit = 100
req.PageSize = 20
```

| Control | Default | Scope |
| --- | --- | --- |
| `Limit` | 200 | Accepted records per source; explicit values 1–1,000,000 |
| `TotalLimit` | 0, no shared cap | Accepted records across the run, up to 1,000,000 |
| `PageSize` | 100 | Requested batch size, adjusted for source limits |
| `WithGlobalCeiling` | 10,000 | Upper bound **per source**, including when `Limit` is higher |
| `WithConcurrency` | 4 | Sources running simultaneously |
| `WithAttempts` | 2 | Total attempts per retryable search fetch |

For each leg, the smallest of its request, engine and provider ceilings wins. Built-ins declare 10,000 records each except bioRxiv (900). Page maxima are 100 for OpenAlex and Crossref, 200 for PubMed, 900 for bioRxiv, 1,000 for Semantic Scholar and 2,000 for arXiv. Semantic Scholar can return a full bulk page even for a small request.

> **Need equal representation?** Concurrent sources compete for the shared allowance. Use separate runs or set per-source limits whose sum fits your budget. Duplicate candidates count toward record limits. Record limits do not cap HTTP calls or charges.

## Timeouts and retries

Pass a `context.WithTimeout` to bound the whole search. Keep its cancel function for a Stop button. Search fetches retry only when `ProviderError.Retryable` is true. The default delay is 250 ms times the attempt number. `WithRetryDelay` replaces that calculation. A longer `Retry-After` hint raises the delay, up to 30 seconds per wait. Cancellation interrupts the wait.

**Next:** [Interpret results →](results.md)
