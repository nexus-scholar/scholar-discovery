# Contributor reference

Keep user instructions and runnable examples in [the guide](../guide/README.md). Only `guide/` is built for GitHub Pages.

- [Vision](VISION.md) and [v1 proposal](V1-SPEC.md) describe design intent.
- [Adapter contracts](PROVIDERS.md) connect public claims to implementation checks.
- [Open issues](https://github.com/nexus-scholar/scholar-discovery/issues) track work. The historical provider probes and roadmap are available in Git history at `b21a5ab`.

## Workflow coverage

Use this map when updating examples or reviewing a change. The [research recipes](../guide/workflows.md) hold the settings and rationale.

| Audience and task | Behavior to exercise | Failure case to demonstrate |
| --- | --- | --- |
| Student exploring a topic | Optional purpose, concept groups, plan preview, small `TotalLimit` | Free-text approximation changes the question |
| Rapid review team | Deadline, page progress, retained records | Cancellation after one page |
| Information specialist running a systematic search | Explicit sources, `Strict`, translations, stored request and plan | Skipped required source despite successful planning |
| Scoping or bibliometric analyst | Year windows, totals, record keys and source IDs | Local filtering removes the total |
| Meta-analyst screening candidates | DOI and title/year matches, tri-state access | Two papers report one study |
| Umbrella or narrative reviewer | `Types`, `Resolve`, forward and backward reads | Bounded citation page with no next cursor |
| Preprint or living review team | `Sort`, repeat plans, bioRxiv metadata | Same preprint gains a journal DOI |
| Agent host | Explicit approval, typed errors and budget status | Reject unknown request fields or an altered plan |

## Preview and publish

Run from the repository root with [uv](https://docs.astral.sh/uv/):

```sh
uvx --from mkdocs==1.6.1 --with mkdocs-material==9.7.1 mkdocs serve --strict
```

The Pages workflow validates guide changes on pull requests. To publish, select **Settings → Pages → Source → GitHub Actions**, then run **Actions → Guide → Run workflow** on `main`. Deployment is manual. Keep generated HTML out of Git.
