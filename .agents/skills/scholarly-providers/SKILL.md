---
name: scholarly-providers
description: Implement, extend, review, or test scholarly provider adapters and their HTTP behavior.
---

# Scholarly provider adapters

Use this when changing `providers/` or a provider-facing contract.

1. Read the provider interface and existing sibling adapters and tests. Check current upstream documentation for endpoint, query semantics, paging, rate limits, credentials, and terms when behavior depends on them; cite relevant sources in the change description. Do not guess.
2. Report capabilities and unsupported filters honestly. Keep translation deterministic and network-free; ensure fetch executes the translated plan. Do not silently broaden a query.
3. Preserve source identity, normalize only supported fields, and avoid inventing values. Handle pagination termination, malformed data, cancellation and partial results explicitly.
4. Keep credentials and sensitive response bodies out of errors, serialized results and logs. Bound response sizes and retries; use configurable clients and respect provider rate limits.
5. Write offline tests using `httptest`: request shape, response mapping, pagination, error handling, cancellation and capability disclosures as applicable. Avoid real credentials and live network calls.
6. Update provider documentation and examples if behavior or configuration changes. Run `gofmt`, `go test ./...` and `go vet ./...`.
