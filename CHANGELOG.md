# Changelog

## [v0.1.1](https://github.com/nexus-scholar/scholar-discovery/releases/tag/v0.1.1)

Records with matching titles can now remain distinct when a provider supplies neither a native identifier nor a DOI. See [synthetic identifiers](guide/results.md#recognize-synthetic-identifiers) before comparing stored runs across versions.

## v0.1.0

### Plan schema and compatibility (issue [#33](https://github.com/nexus-scholar/scholar-discovery/issues/33))

- **Schema version.** `Plan` gains `SchemaVersion int`
  (`json:"schema_version"`), stamped `1` by `Plan` and included in the
  plan digest. `Result` carries it through its nested `Plan`. A legacy
  persisted plan without the field decodes as `0`, still unmarshals and
  still runs (`Run` revalidates regardless of digest), but its stored
  pre-freeze digest no longer verifies: the freeze digest always
  serializes `schema_version`, even `0`, where pre-freeze digests had no
  such field.
  - *Migration:* re-plan persisted plans to restore digest verification.
    Plans that only need to run may be kept as-is.
- **JSON tags.** `Progress.Provider`, `Progress.Records` and
  `Progress.Fetched` now serialize as snake_case `provider`, `records`
  and `fetched` (previously the untagged capitalized Go field names,
  alongside the already-tagged `event`). `Invalid.Field` and
  `Invalid.Message` gain `json:"field"` / `json:"message"` tags.
  - *Migration:* point strict JSON consumers at the snake_case keys.
    Go decoders need no change: case-insensitive field matching still
    decodes the legacy capitalized payloads.
- **Removed constants.** `RunRunning` and `RunInterrupted` are removed;
  they were never emitted by any code path.
  - *Migration:* delete any references; they cannot be replaced because
    no run ever reported those statuses.
- **New enum constants (additive, values unchanged).** `SortDefault`,
  `SortRelevance`, `SortNewest`, `SortMostCited`; `TypeArticle`,
  `TypeBook`, `TypeDataset`, `TypeDissertation`, `TypePreprint`,
  `TypeReview`; `CapSourceRequest`, `CapSourceProviderCeiling`,
  `CapSourceEngineCeiling`; `CredentialNotRequired`, `CredentialPresent`,
  `CredentialKeylessSharedBudget`; and `DimensionFromYear`,
  `DimensionToYear`, `DimensionYearRange`, `DimensionLanguages`,
  `DimensionOpenAccess`, `DimensionTypes`, `DimensionSort`.
  - *Migration:* none required. `Record.Type` remains a provider-native
    passthrough and is not limited to the `Type*` query vocabulary;
    consumers should tolerate unknown `Code`, leg/run `Status` and
    record-type strings.
- **Zero-value guards.** Registration on a zero-value `Registry` now
  lazy-initializes its map; nil `Registry` reads and `Run`/`RunWithProgress`
  on a nil `Engine` or an engine with a nil/empty registry fail as a
  failed `Result` instead of panicking; `httpx.Get` accepts a nil client
  (falls back to `http.DefaultClient`).
- **Citation scope decided.** Citation traversal is in v1 as a
  direct-call surface only (`PlanCitations` plus caller-driven
  `CitationPage`, caller-owned bounds). No functional change.

### Wave 2 hardening ([#38](https://github.com/nexus-scholar/scholar-discovery/pull/38))

- A run-level runtime bound now applies by default: `Engine.MaxRuntime`
  (option `WithMaxRuntime`), defaulting to 10 minutes when the caller set
  no deadline, so deadline-less runs cannot hang indefinitely.
- `Result.BudgetExhausted` is now truthful: it is set only when the
  per-run cap was fully consumed and at least one leg stopped because it
  wanted more records than the spent budget allowed.
- Panics in provider `Fetch`, `RetryDelay`, progress callbacks and
  `Describe` during plan revalidation are contained to their leg
  (`LegFailed` with a sanitized error) instead of crashing the process.
- Plans are defensively revalidated at `Run` entry regardless of stored
  digest: caps, page sizes, `TotalLimit` and leg counts are clamped.
- Record-field and metadata sanitization coverage was completed on the
  resolve and citation paths, and provider identifiers are
  segment-escaped against dot-segment endpoint escape.
- Cleartext `http://` provider base URLs are upgraded to `https://`
  (except loopback hosts) in `httpx.NormalizeBaseURL`.
  - *Migration:* runs that relied on hanging until caller cancellation
    now end capped at the runtime bound. Handcrafted plans may run with
    clamped caps/page sizes rather than their literal values. Loopback
    test servers are unaffected by the scheme upgrade.

### Wave 1 hardening ([#37](https://github.com/nexus-scholar/scholar-discovery/pull/37))

- OpenAlex abstract reconstruction is capped against provider-claimed
  positions, so a pathological `abstract_inverted_index` can no longer
  force unbounded allocation; such abstracts are dropped instead.
- Paging now terminates on no-progress conditions (cursor cycles,
  repeated records under fresh cursors, and an absolute per-leg page
  bound), ending the leg capped instead of looping until cancellation.
- Credentialed redirects are refused across hosts and on https→http
  downgrades, and the `Referer` header is stripped on same-host
  redirects, so credentials cannot leak to another origin.
- Cancelled limiter waits reclaim their slots instead of permanently
  consuming them.
- Oversized provider pages are buffered by the engine and drained across
  serves instead of discarding the excess past the requested page size.
  - *Migration:* none for callers. Legs that previously looped forever
    now end `capped` with a note; records beyond a page that were
    previously dropped silently are now reachable.

### Typed query model ([#23](https://github.com/nexus-scholar/scholar-discovery/pull/23))

- `Query.Types` (closed vocabulary) and `Query.Sort` presets, with
  per-provider applied/unapplied reporting in translations.
- Strict planning (`Request.Strict`): planning refuses when a requested
  dimension cannot be represented, returning the populated plan with a
  structured `Invalid` error on field `strict`.
- `Request.TotalLimit`: an exact per-run record cap enforced by
  reservation across concurrent legs, reported via
  `Result.BudgetExhausted`.
- `Record.Metadata`: bounded provider-specific metadata, sanitized on
  acceptance; bioRxiv populates `published_doi` and `license`.
- `Request.Purpose` is now optional: empty disables purpose gating.
  - *Migration:* the plan digest now includes `total_limit`, so digests
    stored before this change no longer verify; re-plan to refresh them.
    Unsupported `Types`/`Sort` values are now validation errors instead
    of being passed through silently.

### Progress events and provider retries ([#17](https://github.com/nexus-scholar/scholar-discovery/pull/17))

- `Progress.Event` was added (`json:"event"`, value `ProgressPage` —
  `"page"`); the older `Progress` fields kept their then-existing
  capitalized JSON keys at that time (snake_case since the freeze pass
  above). Payloads from before this change decode with an empty `Event`.
- `ProviderError.RetryAfter` carries a provider `Retry-After` hint and
  serializes as `retry_after_ms` (integer milliseconds, omitted when
  absent); the engine honors it as a floor under its backoff, capped
  per wait.
- The OpenAlex `select` projection was bounded to the works fields the
  adapter reads, and a runnable offline `examples/runner` was added.
  - *Migration:* none required; both additions are backward compatible
    for decoders.

### Configuration ergonomics ([#11](https://github.com/nexus-scholar/scholar-discovery/pull/11))

- Additive configuration only: `providers.Config.Timeout`,
  `providers.Config.BaseURLs`, and `Engine` construction options
  (`WithConcurrency`, `WithAttempts`, `WithGlobalCeiling`,
  `WithRetryDelay`).
  - *Migration:* none required.

### Provider capability upgrades ([#10](https://github.com/nexus-scholar/scholar-discovery/pull/10))

- **Breaking:** `Record.OpenAccess` changed from `bool` to `*bool`
  (tri-state): `nil` means unknown (the provider made no access claim)
  and marshals as explicit `null`; a non-nil pointer is the provider's
  answer. `Capabilities.ResolveByID` was added, enabling identifier
  lookups alongside `ResolveByDOI`. PubMed API-key/tool configuration
  and OpenAlex keyless shared-budget reporting were added.
  - *Migration:* code that read `record.OpenAccess` as a boolean must
    now check for `nil` before dereferencing, and must not treat
    unknown (`nil`) as closed. Providers that support identifier
    lookups should declare `ResolveByID`.
