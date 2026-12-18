# Proposed v1 specification

**Status:** v1 contract freeze candidate — the public API and serialized shapes are proposed for freeze (see the schema-versioning and citation-scope decisions below), but this is not yet a released or stable v1. The freeze remains pending three gates: a regression audit, the Nexus integration exercise, and docs reconciliation. Until those gates pass, names and details may still change; verify behavior against tests and code. The release acceptance checklist below stays unchecked until each item is actually verified.

## Product goal

A Go developer can integrate scholarly discovery into an application, understand and control a search before making network requests, retrieve bounded results from multiple sources, and explain the outcome—including uncertainty and partial failure—to a human or machine consumer.

### Core user journeys

1. **Explore:** discover configured providers and capabilities, preview a query, then retrieve a small bounded result set.
2. **Research workflow:** persist a plan and execution report outside the library for audit and comparison, including provider-specific limitations.
3. **Build an agent tool:** expose provider listing, planning, execution, and identifier lookup as separate operations. The host validates inputs and enforces access and budgets.
4. **Extend:** implement a provider, test it offline against the contract, and register it without modifying the library.

## Scope and requirements

### 1. Provider registry and capabilities

- Register custom providers and select them explicitly; allow a documented default set. Duplicate provider keys must have documented, deterministic behavior.
- Describe each provider's supported operations, filters, paging, limits, and availability without network access or exposing credentials.
- Keep search as a small provider contract; use optional capabilities for identifier lookup and citation traversal. Unsupported operations must return an explicit typed outcome.
- Ship the existing OpenAlex, Crossref, Semantic Scholar, arXiv, PubMed, and bioRxiv adapters, subject to their upstream availability and terms. Document per-provider limitations and credentials. No claim of equivalent coverage.

### 2. Structured queries and planning

- Support a portable structured scholarly query with concept terms, AND/OR grouping, year range, language, open-access, and publication-type filtering where providers support them. Publication types use the closed vocabulary `article`, `book`, `dataset`, `dissertation`, `preprint`, and `review`. Sorting uses the presets `relevance` (the default when unset), `newest`, and `most_cited`.
- Produce a plan without network calls: selected providers, translated query, effective limits, applied and unapplied filters, and warnings. Translation must report meaningful changes.
- Support **strict** mode (`Request.Strict`), which refuses planning when requested semantics cannot be represented, and **best-effort** mode (the default), which proceeds with explicit per-provider warnings. Strict planning returns the populated plan with a structured `Invalid` error on field `strict` naming each offending provider and its dimensions. The trigger dimensions are `from_year`, `to_year`, `year_range`, `languages`, `open_access`, `types`, and `sort`; a `sort` of `relevance` is the default no-op and does not trigger. Structural approximations such as `boolean_operators` and skipped legs do not trigger refusal.
- Decouple the public search operation from Nexus-specific purpose categories; if presets remain, they are optional conveniences rather than a prerequisite. Purpose is optional: an empty purpose is valid, disables per-provider purpose gating, and lets all selected available providers run; a non-empty purpose keeps its existing validation and gating.
- Validate inputs and report structured, actionable errors. Query and safety limits have documented defaults; application-configurable limits must not override upstream hard limits.

### 3. Execution and results

- Provide blocking execution and page/record progress delivery. Bound concurrency, request count or pages, records, retry attempts, and elapsed time; support context cancellation. Explain whether each limit applies per provider or per run. For records, `Limit` is per provider leg and `TotalLimit` is a per-run cap enforced exactly by reservation across concurrent legs; when it stops a leg, that leg is capped and noted and `Result.BudgetExhausted` is true.
- Provide per-provider statuses, counts, warnings, translated queries, and typed, sanitized errors. A provider failure must not silently discard successful results. Distinguish no matches, incomplete coverage, cancellation, and failure.
- Progress events identify the provider, event type, and cumulative counts. Document callback ordering, concurrency, backpressure, cancellation, and whether streamed records can later receive duplicate annotations. A final outcome remains available.
- Support identifier lookup where available. Citation operations are in v1 as a direct-call surface only (see the design decision below): `PlanCitations` plans offline and the caller drives `CitationPage` with caller-owned bounds; the engine never executes citation runs.
- Make duplicate handling explicit: preserve source records, annotate evidence rather than silently merging, and document matching rules and limitations.

### 4. Records and provenance

- Offer a documented normalized scholarly record with stable source/provider identity, identifiers, title, authors, publication information, links, and other fields supported consistently enough to be useful.
- Represent unknown values distinctly from negative values, especially open-access status. Never fabricate missing metadata.
- Preserve at least record-level provider provenance and retrieval context. Clearly distinguish this from field-level provenance, which is deferred.
- Provide a bounded path for provider-specific metadata through `Record.Metadata` (outer key: provider key; inner keys: snake_case field names; values: single-line strings, `json:"metadata,omitempty"`). The engine sanitizes metadata on record acceptance for every adapter, including custom ones: keys are trimmed and empties dropped, value whitespace is collapsed, and counts/lengths are capped (4 providers, 8 fields per provider, 200 runes per value; excess dropped deterministically, never failing a leg). bioRxiv populates `published_doi` and `license` when present upstream. This record-level path does not replace the deferred field-level provenance above.

### 5. Configuration and transport

- Allow configurable HTTP clients, timeouts, credentials, contact information, retry/backoff, per-provider rate limits, and concurrency. Provide conservative defaults and explain that in-process rate limiting is not shared between processes.
- Do not leak credentials, raw response bodies, or sensitive request details in default errors, logs, events, or serialized plans.
- Make retries bounded and cancellation-aware; respect `Retry-After` when supported. Document what is and is not retried.
- Allow provider-specific hard limits to take precedence over more permissive application settings.

### 6. Agent-ready integration

- Define stable, JSON-serializable request, plan, result, capability, progress, and error shapes, with documented field semantics and examples. A future wrapper can publish these as tool schemas without relying on free-form output.
- Make planning a distinct, side-effect-free operation and network execution explicit. Return structured warnings and source links so a host can inform users and ground downstream work.
- Support caller-provided budgets for provider count, records, pages/requests, runtime and concurrency; make budget exhaustion machine-readable. The record budget is the per-run `TotalLimit` (separate from the per-leg `Limit`), enforced exactly across concurrent legs, with exhaustion reported as `Result.BudgetExhausted` plus a capped, noted leg. The host is responsible for authorization, approvals, quotas, and isolation.
- Treat provider content as untrusted data. Do not execute instructions found in titles, abstracts, links, or error messages. A host that fetches URLs or sends content to a model must apply its own security controls.
- Do not require an LLM, agent framework, MCP SDK, service, or API key for an AI provider. Building an MCP server is out of scope.

### 7. Developer experience

- Include a quickstart, provider configuration and capability matrix, extension guide with a minimal provider, and examples of planning, partial failure, progress and cancellation.
- Supply deterministic fake providers and reusable provider-contract tests; tests must not depend on live third-party APIs.
- Document minimum Go version, versioning and compatibility policy, upstream terms and attribution considerations.
- Nexus integration is an acceptance exercise: adapt Nexus to use the module while leaving workspace, authorization and persistence in Nexus. Preserve Nexus behavior with its existing tests; do not couple the library to Nexus.

## Explicitly out of scope for v1

MCP server, LLM calls, autonomous agents, hosted services, durable queues, databases, cross-process coordination, full-text retrieval, automatic systematic-review conclusions, and guaranteed exhaustive retrieval. See the roadmap for other deferred ideas.

## Release acceptance checklist

- [ ] Public APIs and serialized contracts are documented; compatibility and pre-v1 migration are explained.
- [ ] All scope requirements above are implemented or explicitly removed through a spec revision—not merely present in the roadmap.
- [ ] Tests cover planning without network access, unsupported filters in both modes, provider extension, budgets, cancellation, partial failures, rate limiting, progress semantics, and provenance.
- [ ] A standalone example works without Nexus or Laravel; an agent-tool wrapper can be built around the documented structured operations without modifying core code.
- [ ] Nexus consumes the library and its relevant tests pass; original application policy remains outside the library.
- [ ] Provider-specific limitations and licensing/usage considerations are reviewed; no live network is required by the standard test suite.
- [ ] `go test ./...` and `go vet ./...` pass, and a versioned release is published only after review.

## Design questions to resolve during implementation

- Schema versioning: **decided.** `Plan.SchemaVersion` (`json:"schema_version"`) is stamped `1` by `Plan` and included in the plan digest (always serialized into the digest input, even when `0`). `0` denotes a legacy pre-freeze plan: it still unmarshals and runs (Run revalidates regardless of digest), but its stored pre-freeze digest is unverifiable against the freeze digest. The exact public Go API is otherwise part of the freeze candidate above, pending the regression-audit, Nexus, and docs gates.
- The smallest common record model and safe representation of provider-specific fields.
- Precise strict-mode equivalence rules and per-provider translation diagnostics.
- Default global vs per-provider budget allocation and ordering guarantees for streamed events.
- Citation traversal in v1: **decided** — in v1 as a direct-call surface only (`Engine.PlanCitations` plus caller-driven `CitationPage`, with caller-owned bounds). The engine does not execute citation runs.
