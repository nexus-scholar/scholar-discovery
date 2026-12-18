# Vision: scholarly discovery as a building block

**Status:** Product direction, not a promise that every idea will be implemented.

Scholar Discovery aims to make scholarly metadata discovery dependable, explainable, and composable across providers. It is a Go library for applications, research workflows, and agent developers who need more than a collection of API wrappers.

Its contribution is the combination of a portable search model, provider-aware planning, honest reporting of differences and failures, normalized results with source context, and safe execution controls. A consumer should be able to see what was searched, where, what could not be applied, and how complete the result is.

## Design principles

1. **Scholarship first.** Model scholarly works and discovery, not arbitrary search domains. Do not claim access to full text or complete scholarly coverage.
2. **Explain rather than hide differences.** Providers have different coverage, filters, ranking, and query semantics. Never present a translated search as equivalent when it is not.
3. **Composable by default.** Applications own persistence, authorization, user interaction, queues, and business policies. The library can be embedded without Laravel, Nexus, a database, or an AI service.
4. **Safe, bounded execution.** Network access is explicit; requests, time, concurrency, retries, and output must be controllable. Respect provider terms.
5. **Provenance over false certainty.** Preserve source identity and distinguish missing data from negative claims. Duplicate matches are evidence, not proof that records are identical.
6. **Agent-friendly, not agent-dependent.** Structured operations and results should be usable by code, an AI agent, or a future MCP wrapper. No model, MCP server, or autonomous research workflow belongs in the core.
7. **Small, stable seams.** Prefer proven interfaces and useful defaults over making every internal step a plugin.

## Intended users

- A research application searching several scholarly sources and presenting limitations to users.
- A research pipeline harvesting metadata with controlled resource use and reproducible plans.
- An AI agent developer wrapping explicit discovery operations as tools, with permissions and budgets managed by the host.
- A provider author integrating another scholarly source without editing the core.

## What this is not

The library is not a literature-review author, source-quality judge, full-text repository, reference manager, hosted search service, or guarantee of exhaustive coverage. Search results and abstracts are untrusted source data, not instructions to an agent.

See the [v1 proposal](V1-SPEC.md) and [open issues](https://github.com/nexus-scholar/scholar-discovery/issues) for scope and priorities.
