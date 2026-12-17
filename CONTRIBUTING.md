# Contributing

Keep changes small and reviewable. This is an early-stage library: the [v1 spec](docs/V1-SPEC.md) is a target, not a list of finished features. Check existing issues or discuss substantial API changes before investing in a large implementation.

## Everyday workflow

1. Start from an up-to-date `main` and create a short-lived branch, for example `feat/strict-query-plans` or `fix/crossref-paging`.
2. Make one cohesive change. Include offline tests and update documentation or examples when behavior changes.
3. Run the checks below. Commit with a short, descriptive subject; there is no required commit-message format.
4. Push the branch and open a pull request explaining the problem, approach, public API or behavior changes, checks run, and limitations. Link an issue when one exists; an issue is not required for a small fix.
5. Wait for CI. Request review when another maintainer is available; a solo maintainer can self-review the diff and merge once checks pass. Prefer squash merging to keep `main` readable, and delete the branch after merge.

Do not force-push shared branches, commit credentials, or push directly to `main` for ordinary changes. These are conventions, not branch protection: repository settings may not enforce them. Never merge someone else's work or publish a release without authorization.

## Local checks

Use the Go version specified by `go.mod` or a compatible newer version.

```sh
gofmt -w path/to/changed.go
go test ./...
go vet ./...
go test -race ./...
```

The race detector requires a supported platform and C toolchain. If unavailable, report that and rely on CI rather than claiming it passed. Tests must run offline; use fake providers or `httptest`, not live services or personal API keys. For documentation-only changes, inspect links and rendered Markdown; running Go checks is optional.

## Compatibility and releases

Before v1, use `v0.x.y` tags for intentionally published releases; public APIs may change, but document breaking changes and migration guidance in the PR and release notes. Once v1 is published, follow [Semantic Versioning](https://semver.org/) for exported API and documented behavior. For Go modules, a future v2 needs a `/v2` module path.

A maintainer releases from a clean, tested commit on `main`: summarize changes and compatibility notes, create an annotated version tag, push it, and publish GitHub release notes. Tags and releases require explicit maintainer authorization. Do not create a release for every merge.

## Security and provider usage

Do not put secrets, private data or exploitable details in a public issue. If private vulnerability reporting is enabled, use GitHub's private security advisory feature; otherwise contact a repository maintainer privately. Respect each provider's usage terms, rate limits, attribution and redistribution rules.
