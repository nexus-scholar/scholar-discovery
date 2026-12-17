# Ideas and roadmap

This is an idea inventory, not a schedule or a commitment. The [v1 specification](V1-SPEC.md) defines the proposed first release; work here should be prioritized only after real use validates it.

## Before v1: turn the extraction into a product

1. Audit current public behavior against the v1 spec; create small issues with acceptance criteria.
2. Separate Nexus-specific purposes and hard-coded policy from reusable search behavior.
3. Improve structured plans, strict/best-effort translation, typed outcomes, provenance, and budgets.
4. Harden provider configuration, rate limiting, retries, progress, tests, and documentation.
5. Integrate the library back into Nexus and use the experience to refine the API.

## Provider and query extensibility

- Additional scholarly providers and community-maintained adapters; provider contract test kit and conformance reports.
- Replaceable or wrappable query translators, richer query expressions and fielded search.
- Provider-native queries as an explicit escape hatch, with clear loss of portability and input safety.
- Configurable local filtering, ranking and enrichment, keeping raw source semantics visible.
- Provider capability discovery and change tracking as APIs evolve.

## Records, identity and evidence

- Extensible normalized fields and namespaced provider-specific metadata; opt-in raw payloads with size, privacy and licensing controls.
- Field-level provenance and conflict representation; choose among sources without erasing disagreements.
- Configurable deduplication, matching policies and optional merging. Explain exact vs fuzzy evidence and avoid treating fuzzy matches as certain.
- Additional identifiers, richer author and venue metadata, retraction/correction signals, and open-access locations, subject to source coverage.

## Execution and scale

- More expressive lifecycle events, asynchronous adapters, resumable cursors and checkpoints. Applications own durable persistence and queues.
- Pluggable rate limiters for distributed deployments; per-credential budgets, adaptive throttling and provider-aware retry policies.
- Optional caching with explicit freshness, privacy and provider-term controls.
- Streaming with bounded memory, backpressure and clear ordering; configurable execution strategies where real use justifies them.
- Metrics, tracing and logging hooks without imposing a particular observability stack.

## Reproducibility and quality

- Versioned execution manifests recording query, translations, provider versions, timestamps, truncation, errors and limits.
- Compare runs and explain changed coverage or provider capabilities, without implying a remote provider can replay historic results exactly.
- Provider fixtures, integration test guidance and independently runnable conformance suites.

## AI and future integrations

- Schema examples for tool-calling clients and guidance for building an external MCP server; the library remains independent of both.
- Machine-readable provenance, uncertainty and budget outcomes so hosts can ground answers and avoid misleading claims.
- Optional application-level enrichment or embeddings through user-provided integrations—not a required AI dependency or a substitute for source evidence.
- Guidance for treating retrieved content as untrusted, preventing prompt injection, and protecting credentials and user data.

## Open trade-offs

- How much provider-specific richness belongs in a stable common model?
- Which query changes are safe in best-effort mode, and when must strict mode reject them?
- What guarantees can streaming make before cross-provider duplicate analysis completes?
- What should be configurable through small interfaces versus ordinary Go composition?
