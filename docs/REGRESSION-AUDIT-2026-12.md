# Regression audit addendum — December 2026

**Status:** Independent verification of the wave-1/wave-2/freeze fixes against every finding in [PRODUCTION-AUDIT-2026-12.md](PRODUCTION-AUDIT-2026-12.md). Audited tree: `515e7cb` (post-#33 freeze). Method: four parallel read-only auditors (wave-1, wave-2 engine, sanitization/security, freeze contracts), each required to produce executed evidence — targeted test runs (incl. `-race -count=1`, fuzz runs) and throwaway probe programs outside the repo — rather than code reading alone. No repository files were changed by the auditors.

## Verdict summary

**No original finding regressed.** Both P0 mechanisms are fixed (one with a residual output-size gap, below); all P1 fixes hold under probe; the freeze contracts verify in both JSON directions. Residuals are one P1 (borderline P0), several P2 classification/hygiene completions, and P3 nits — filed as #40–#45.

| Original finding | Verdict | Evidence highlights |
|---|---|---|
| P0-1 Abstract bomb (span) | **PARTIAL** | Span cap + sparse rebuild verified (10⁹/MaxInt64/sparse → `""` in ~1 ms; 20s fuzz 216,721 execs PASS; dense legit abstracts byte-identical). Residual: Join output amplification (#40) |
| P0-2 No-progress paging | **FIXED** | Cycle/replay/all-dup/all-missing-ID probes terminate capped; per-batch accounting survives the #28 buffer interaction (sparse oversized batch completes) |
| P1-1 Redirect leakage | **FIXED** (built-in credential set) | Two-server probes: cross-host/downgrade refused with target hit-count 0; same-host allowed, `Referer=""`; generic `Authorization`/`Cookie` classification residual → #44 |
| P1-2 Oversized pages | **FIXED** | Chunk probe: 250 records, 1 fetch, hole-free, progress `[100 200 250]`; TotalLimit exact under oversized pages |
| P1-3 Limiter slots | **FIXED** (tail case) | Real-clock probes: tail-cancel churn ~70 ms vs ~360 ms unreclaimed; spacing holds; non-tail holes residual → #44 |
| BudgetExhausted latch | **FIXED** | 60-trial reserve-wait probe: flag never latched on transient zero; exact-at-cap natural completion = false |
| Elapsed bound | **PARTIAL** | Default/explicit bound + cause distinction verified at loop-top/reserve/fetch paths; slot-waiter and serve-expiry classifications inconsistent → #41 |
| Retained-size caps | **PARTIAL** | Field caps + rune boundaries verified; `Record.Provider` and metadata *keys* uncapped → #42 |
| Engine hardening bundle | **FIXED** except bound classification (#41) | Panic-in-Fetch/callback/RetryDelay probes: single settle, secrets absent, siblings preserved; handcrafted-plan matrix behaves as designed; progress mutation isolation verified |
| Sanitization coverage | **FIXED** core, **PARTIAL** notes | Resolve/citation metadata bounds probed; field hygiene + URL allowlist + escaping + https all hold under bypass attempts; `Translated.Notes`/handcrafted `SkipReason` raw → #42 |
| Freeze F1 schema version | **FIXED** (gate residual) | Stamp/digest/legacy verified by probe; future-version (`≥2`) plans still execute → #43 |
| Freeze F2/F3 JSON keys | **FIXED** | Both-direction decode probed (legacy capitalized incl. Records-bearing payloads); tag audit shows no other changes |
| Freeze F4 enums | **FIXED** | Values match pre-freeze wire literals; migrations complete (grep-verified); `SortDefault ≠ SortRelevance` semantics undocumented → #43 |
| Freeze F5 dead constants | **FIXED** | Absent repo-wide except audit/CHANGELOG history |
| Freeze F7 zero-value | **FIXED** | All probed paths graceful (registry, engine, httpx nil client, zero-value adapters); nil-ctx `Run` panic remains → #45 |
| Freeze F6/F10/F11 docs | **PARTIAL** (low) | Engine/Fake/BaseURL/null-shape documentation gaps → #45 (comments) |
| Freeze F12 citations | **FIXED** | Scope recorded; no engine runner exists, as decided |
| CHANGELOG accuracy | **ACCURATE** | Every spot-checked claim verified against history/code |

## Residual findings (filed)

| Issue | Severity | Summary |
|---|---|---|
| #40 | P1 (borderline P0) | `rebuildAbstract` Join amplification: one long word at N positions → N·len(word) output (measured 1378×); needs an in-adapter byte budget before Join |
| #41 | P2 | Runtime-bound classification: slot waiter mislabelled cancelled (poisons run status); engine expiry during a serve can still yield complete/succeeded |
| #42 | P2 | Hygiene completion: `Translated.Notes` cleaning, handcrafted `SkipReason` cleaning, metadata key cap, `Record.Provider` sanitization, whitespace-scheme URLs, PubMed warning values |
| #43 | P2 | `SchemaVersion ≥ 2` must not silently execute; document `SortDefault ≠ SortRelevance` |
| #44 | P2 | Transport bounds: seen-cursor token retention, limiter non-tail holes, redirect classification for generic Authorization/Cookie callers |
| #45 | P3 | Nits: ProviderID dedupe-after-truncation, clamp-on-Describe-panic, `stoppedByCap` race (theoretical), nil-ctx guard, contract comment completions (httpx supported declaration, null/empty table) |

Also noted for the documentation-reconciliation gate (other session): `guide/agents.md:74` still lists capitalized Progress keys; `guide/configuration.md` uses `SCHOLAR_EMAIL` while the live suite accepts both names.

## Updated readiness position

With #40 fixed, no known P0/P1 remains open against the original audit. The remaining gates are unchanged: residual fixes (#40–#45), documentation reconciliation against the stabilized behavior, the external Nexus integration exercise, and only then a `v0.1.0` tag decision.
