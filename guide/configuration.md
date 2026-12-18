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
    discovery.WithMaxRuntime(2*time.Minute),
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

`HTTPClient` supplies a client copied per source. A positive `Timeout` overrides its timeout; without a supplied client the default is 20 seconds per HTTP request.

### Custom endpoints and redirects

Set `BaseURLs` only from trusted configuration. Built-in adapters trim trailing slashes and upgrade `http` to `https` except for `localhost`, `127.0.0.1` and `::1`. Never let an agent or an end user select an endpoint that receives your credentials.

For requests carrying credentials, the shared HTTP client refuses redirects to another host or port and redirects from HTTPS to HTTP. A refusal returns a non-retryable `bad_request`. Configure the final trusted HTTPS endpoint directly. Ordinary requests without credentials can still follow redirects.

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
| `WithMaxRuntime` | 10 minutes if the caller has no deadline | One search run; see the deadline rules below |

For each leg, the smallest of its request, engine and provider ceilings wins. Built-ins declare 10,000 records each except bioRxiv (900). Page maxima are 100 for OpenAlex and Crossref, 200 for PubMed, 900 for bioRxiv, 1,000 for Semantic Scholar and 2,000 for arXiv. Semantic Scholar can return a full bulk page even for a small request.

> **Need equal representation?** Concurrent sources compete for the shared allowance. Use separate runs or set per-source limits whose sum fits your budget. Duplicate candidates count toward record limits. Record limits do not cap HTTP calls or charges.

### Plan for memory and network use

`RunWithProgress` retains the final records in memory. For a preview, set a small `TotalLimit` even when displaying only a few records at once. For a large review, divide retrieval into documented searches and save each result before starting the next. See [record size limits](results.md#record-size-limits).

The engine stops a leg after three consecutive source pages produce no accepted records. It also limits source pages to three times the effective leg cap plus three. Other [paging safeguards](results.md#reconcile-each-source) can stop it earlier. These counts exclude extra HTTP calls inside a fetch. For a hard request quota, count and enforce requests in the host transport.

## Timeouts and retries

| Configuration | Which deadline applies? | What happens on expiry? |
| --- | --- | --- |
| No caller deadline; `MaxRuntime` zero or negative | Default 10 minutes | Unfinished legs stop as `capped` with a runtime note |
| Caller deadline only, even if longer than 10 minutes | Caller deadline | Unfinished legs report `cancelled` |
| Positive `WithMaxRuntime` | Earlier of engine and caller deadlines | Engine expiry caps; caller expiry cancels |

The quickstart sets a 30-second caller deadline. Adding the two-minute engine limit above still leaves that caller deadline in control. These timers apply to `Run` and `RunWithProgress`. Give `Resolve` and `CitationPage` their own contexts. Cancellation is cooperative: callbacks must return and custom providers must honor the context.

Keep the cancel function from `context.WithTimeout` for a Stop button. Search fetches retry only when `ProviderError.Retryable` is true. The default delay is 250 ms times the attempt number. `WithRetryDelay` replaces that calculation. A longer `Retry-After` hint raises the delay, up to 30 seconds per wait. Cancellation interrupts the wait.

**Next:** [Interpret results →](results.md)
