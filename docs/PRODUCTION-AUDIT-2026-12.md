# Production-readiness audit — December 2026

**Status:** Independent audit findings (read-only; no code changed by the audit itself). Audited tree: `b21a5ab` Go code (HEAD `c347bf8` adds docs only). Method: four parallel read-only auditors (concurrency/budgets, security, resource bounds, API/JSON stability) with file:line evidence; `go vet` clean, tests pass, race detector clean on existing tests. This report consolidates and deduplicates their findings; severities follow the readiness assessment's P0 (blocker) / P1 (hardening) / P2 scheme.

## Executive summary

The library is suitable for controlled production use (single-tenant research applications, internal tools, host-controlled agent tools) with safeguards. It is **not yet v1-ready**: two confirmed remotely-triggerable crash/hang defects (P0-1, P0-2), one conditional credential-leak mechanism (P1-1), silent coverage loss on oversized pages (P1-2), and undecided serialized-contract questions (schema versioning, legacy JSON keys) must be resolved first. Core guarantees that were verified sound: budget reservation accounting (no over-release/double-release on validated plans), accepted-record caps, body-size cap, retry bounding, secret hygiene on all built-in error paths, and query-injection defenses.

## Confirmed P0 findings

### P0-1. OpenAlex abstract rebuild allocates unbounded memory from a provider-controlled integer
`providers/openalex/openalex.go:309-330` sizes `make([]string, highest+1)` from the largest position in the provider-supplied `abstract_inverted_index`. A ~45-byte response (`{"x":[1000000000]}`) forces a ~16 GB allocation; `MaxInt64` overflows to a panic. Reached from every OpenAlex path (Fetch/Resolve/Citations); legs run in goroutines with no `recover()` anywhere, so the host process dies. *Fix direction: cap positions relative to index size before allocating; truncate/reject pathological abstracts; regression tests for huge and overflowing positions.* (Found independently by two auditors.)

### P0-2. No-progress paging can loop forever
Engine loop termination (`discovery/engine.go:583-603`) checks `!HasMore`, raw-empty page, and *immediate* cursor repeat — but `fetched` only increments on accepted records. Cursor cycles (A→B→A), ever-distinct cursors replaying the same records, or all-dropped records (missing IDs/duplicates) stall progress below cap forever (until caller cancellation), hammering the provider at limiter pace. `TotalLimit` does not help: unused reservations are released. Susceptible: OpenAlex, Crossref, Semantic Scholar, bioRxiv. *Fix direction: stop capped after N consecutive zero-accepted pages and/or track seen cursors; add an absolute max-pages-per-leg.*

## P1 findings (fix before declaring production-ready)

| # | Finding | Evidence |
|---|---|---|
| P1-1 | Redirects leak credentials: no `CheckRedirect`; Go copies `x-api-key` cross-host (incl. https→http) and sends full prior URL (query `api_key=…`) as `Referer` | `httpx` (no policy), query keys at `openalex.go:148,196`, `citations.go:79,134`, `pubmed.go:411`; S2 header `semanticscholar.go:375` |
| P1-2 | Oversized pages silently drop excess records and advance cursor past them (Semantic Scholar bulk chunk ≤1000 vs engine page 100 by default): accepted-count correct, coverage holes invisible | `semanticscholar.go:136-178`, `engine.go:554-559,599` |
| P1-3 | Limiter cancelled waits permanently consume slots; reservation horizon drifts under cancel churn on a shared registry | `providers/httpx/limiter.go:29-47` |
| P1-4 | `BudgetExhausted` latches on transient zero (all slots merely in-flight): legs die capped and the flag can be true when the cap was never consumed | `engine.go:470-472,522-527` |
| P1-5 | No engine elapsed-time bound; caller `Timeout:0` client + deadline-less ctx can hang indefinitely (slow-trickle, just-under-timeout pages ×10⁴) | `engine.go:507,539`; `httpx.go:26-44` |
| P1-6 | Retained memory per record unbounded (fields uncapped; caps count records, not bytes): fat abstracts ×10k cap ×8 legs ≈ GBs retained | `discovery.go:291-316`, `engine.go:573-575` |
| P1-7 | Local-filter request amplification: bioRxiv has no absolute scan ceiling (≤27k requests to fill cap under sparsity); arXiv theoretical ≈30k requests ×3s pacing | `biorxiv.go:225-279`, `arxiv.go:214-258` |
| P1-8 | No fuzz tests or benchmarks anywhere (grep: zero `Fuzz`/`Benchmark` funcs) | repo-wide |

## P2 findings (hardening; grouped for follow-up)

- **Sanitization coverage:** `sanitizeMetadata` runs only in `runLeg` (search). `Engine.Resolve` and direct `CitationPage` results bypass it, contradicting the documented 200-rune bound on those paths (security audit). Non-metadata record fields are never engine-sanitized on any path; URLs are raw provider concatenations (downstream XSS/log-injection depends on consumer escaping). Control/bidi characters survive `cleanMessage`/`collapse`; PubMed warning keys are embedded unshortened into notes.
- **Path escaping:** DOI/ID segment escaping leaves `.`/`..` intact — same-host endpoint escape (`openalex.go:301-307`, `crossref.go:292-298`, `semanticscholar.go:365-371`, `biorxiv.go:492-498`). Credentialed `BaseURL`s accept cleartext `http://` without warning.
- **Engine robustness:** no panic containment in leg goroutines (a panicking adapter/callback kills the process instead of failing one leg); slot acquisition and progress-mutex waits are not ctx-aware; cancel during a final page can mislabel leg status vs the documented contract; handcrafted/tampered `Plan`s bypass `TotalLimit`/caps at Run (validation is Plan-time only); progress records share `Metadata` maps with the final result (shallow copy); Plan→Run provider re-registration can feed a v1 translation to a v2 `Fetch`; registry calls `Describe()` (host credential funcs) under the read lock.
- **CPU hazards:** bioRxiv matcher is quadratic/cubic on crafted abstracts and ctx-blind within a page.
- **Custom-provider trust:** errors/skip-reasons from custom `Provider`s pass with length bounds only (no URL/secret redaction); skip reasons are not `cleanMessage`-cleaned. Built-in paths are clean.
- **API/JSON freeze items:** no schema version field (digest already broke once in #23); `Progress` mixed-case legacy keys test-frozen; `Invalid` untagged; dead constants `RunRunning`/`RunInterrupted`; missing enum constants (`Sort*`, `Type*`, `CapSource*`, `Credential*`, dimension names); zero-value panics (`RunWithProgress` nil registry, `Register` on zero `Registry`, `httpx.Get` nil client); citation surface freezes implicitly though the engine never executes citation runs; mutable exported `Engine`/`Fake` fields with undocumented thread-safety contracts.
- **Minor bounds:** no cap on `Languages` count or identifier length (feeds digest/URLs); adapters materialize full envelopes before truncation (transient memory ≈ decoded expansion of 8 MiB).

## Verified sound (audited clean)

- Budget reserve/release on all normal exit paths for validated plans: invariant `remaining + outstanding + committed = TotalLimit` holds; over-release impossible; cancellation releases fully; blocking progress callbacks never hold budget.
- Accepted-record caps end-to-end via `Plan()` (per-leg `min(limit, provider, engine)`, per-run reservation), adapter offset ceilings (PubMed 10k, arXiv 30k), empty-page and repeated-cursor stop conditions for the cases they cover, per-`Fetch` page budgets (arXiv/bioRxiv 30).
- 8 MiB response cap on every built-in request (single `httpx.Get` path; applies post-decompression); Retry-After saturates at parse and caps at 30s/wait in engine; attempts bounded and ctx-interruptible.
- Credential hygiene on built-in paths: secrets never enter persisted plans/descriptors (transport-side only), transport errors collapse to static messages, error text length-bounded, no logging in library code, no `InsecureSkipVerify`.
- Query-term injection defenses in all six adapters (validation + sanitization + quoting + tag stripping); XML/JSON stdlib parser limits otherwise adequate.
- Registry memory safety and goroutine/WaitGroup structure; race detector clean on the existing suite (note: several interleavings above have no existing test coverage).

## Relation to the readiness assessment

Confirmed as accurate, with two corrections recorded during consolidation: documentation strength partly rests on then-uncommitted `guide/` material (docs-only commit `c347bf8` has since landed the guide), and pagination bounds are stronger than the assessment implied (the real holes are P0-2's no-progress loops and P1-5's missing elapsed bound). "Verify translations against real APIs" is partially done (live checks during Dec 2026 swarm work: search/resolve for all six, OpenAlex `select`, Crossref cursor/sort rules, PubMed relevance semantics) but is not yet a repeatable conformance suite. The Nexus integration exercise remains outstanding and is not verifiable from this repository.

## Recommended sequence

1. Fix confirmed P0s (P0-1, P0-2) — small, targeted, regression-tested.
2. Fix P1s in risk order: redirect policy (P1-1), oversized-page handling (P1-2), limiter reclaim (P1-3), `BudgetExhausted` truthfulness (P1-4), elapsed/request budgets and retained-size caps (P1-5…P1-7), fuzz/benchmark baseline (P1-8).
3. Decide the freeze items (schema version or waiver, legacy JSON keys, dead constants, enum constants, citation scope) while changes are still cheap; then tag `v0.1.0` for early adopters.
4. P2 cluster as hardening follow-ups; systematic live-translation conformance checks and the Nexus exercise gate `v1.0.0`.
