---
name: discovery-core
description: Change or review scholarly discovery queries, plans, records, execution, streaming, and public API contracts.
---

# Discovery core

Use this for changes to `discovery/`, its public contracts or execution behavior.

1. Read the current implementation and tests as well as the relevant section of `docs/V1-SPEC.md`; the spec is a target, not a description of existing behavior.
2. Keep planning deterministic and offline. Surface provider translation differences, unsupported filters, truncation, failures and incomplete coverage instead of implying equivalence or completeness.
3. Keep records source-attributed; distinguish missing values from known negatives. Do not silently merge source records or present uncertain duplicate evidence as fact.
4. For execution changes, specify limit scope, cancellation, concurrency, callback ordering and backpressure. Preserve successful results on partial failures and avoid leaking secrets.
5. Design structured, serializable inputs and outcomes suitable for an agent wrapper, but do not introduce an LLM, MCP server, persistence or framework dependency into the core.
6. Add focused deterministic tests, including error and cancellation paths. For concurrent code run the race detector when available. Update Go docs, README examples and the v1 spec when contracts or design decisions change.
7. Consider compatibility before changing exported symbols, semantics or JSON fields. Describe breaking changes explicitly, even before v1.
