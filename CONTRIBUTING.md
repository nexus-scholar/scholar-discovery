# Contributing

Keep changes small and reviewable. Read the [public guide](guide/README.md) and [adapter contracts](docs/PROVIDERS.md) before changing provider behavior. Check existing issues or discuss substantial API changes before investing in a large implementation.

## Everyday workflow

1. Start from an up-to-date `main` and create a short-lived branch, for example `feat/strict-query-plans` or `fix/crossref-paging`.
2. Make one cohesive change. Include offline tests and update documentation or examples when behavior changes.
3. Run the checks below. Commit with a short, descriptive subject; there is no required commit-message format.
4. Push the branch and open a pull request explaining the problem, approach, public API or behavior changes, checks run, and limitations. Link an issue when one exists; an issue is not required for a small fix.
5. Wait for CI and address review feedback.

## Local checks

Use the Go version specified by `go.mod` or a compatible newer version.

```sh
gofmt -w path/to/changed.go
go test ./...
go vet ./...
go test -race ./...
```

The race detector requires a supported platform and C toolchain. If unavailable, report that and rely on CI rather than claiming it passed. Tests must run offline; use fake providers or `httptest`, not live services or personal API keys. For documentation-only changes, inspect links and rendered Markdown; running Go checks is optional.

## Compatibility

Explain any breaking changes and include migration guidance in the pull request.

## Security and provider usage

Do not put secrets, private data or exploitable details in a public issue. If private vulnerability reporting is enabled, use GitHub's private security advisory feature; otherwise contact a repository maintainer privately. Respect each provider's usage terms, rate limits, attribution and redistribution rules.
