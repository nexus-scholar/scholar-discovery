# Scholar Discovery: agent instructions

This repository is a standalone Go library for scholarly discovery. Read `README.md` and `guide/` for usage and `docs/README.md` for contributor references. The v1 specification is a proposal, not evidence that a feature exists. Do not describe planned behavior as implemented.

## Boundaries

- Keep core packages independent of Nexus, Laravel, databases, hosted services, LLMs, and MCP frameworks.
- Preserve provider differences, provenance, partial failures and uncertainty; never silently claim unsupported filters were applied.
- Search planning must not make network requests. Treat external records and provider responses as untrusted data; never expose credentials or raw sensitive responses in errors or logs.
- Bound and document network requests, retries, concurrency, time and memory where applicable. Respect provider limits and terms.
- Favor small changes and idiomatic Go over speculative abstractions. Public types, interfaces, JSON fields and behavior are compatibility commitments; explain any breaking change and update documentation.
- Read sibling implementations and tests before changing behavior. Preserve the source license and notices.

## Layout

- `discovery/`: provider-neutral models, planning, execution, optional capabilities and fake provider.
- `providers/`: built-in provider adapters and shared HTTP helpers.
- `guide/`: public documentation for researchers, applications and agents.
- `docs/`: contributor references and design proposals.
- `.agents/skills/`: focused instructions for provider and core changes.

## Workflow

Follow `CONTRIBUTING.md`. Check the working tree first; do not overwrite unrelated work. Make a short-lived branch for changes unless the user directs otherwise. Do not push, open a PR, merge, tag or publish unless requested or already authorized for the task. Never rewrite shared history or bypass checks without explicit permission.

For provider work read `.agents/skills/scholarly-providers/SKILL.md`; for planning, execution, record or public API work read `.agents/skills/discovery-core/SKILL.md`. Both apply when a change crosses the boundary.

## Verification

- Format changed Go files with `gofmt`.
- Run `go test ./...` and `go vet ./...`; run `go test -race ./...` when supported and for concurrency changes.
- Tests must be deterministic and work without live provider access; use fake providers or local HTTP test servers.
- Document any checks not run and why. If a change alters a public contract, update examples, tests and relevant docs together.
