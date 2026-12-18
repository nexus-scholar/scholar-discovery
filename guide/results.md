[Scholar Discovery](README.md) / Evidence

# Read a search report

Start with `result.Status`, then open `result.Legs`. Two searches can both return zero papers for very different reasons.

| Run status | What to do |
| --- | --- |
| `succeeded` | Read notes and translations. All legs finished; a source may still have ignored a filter. |
| `partial` | Keep the records. Identify skipped, failed or capped sources before reporting coverage. |
| `failed` | Check `result.Error` and leg errors. No source could run or all running sources failed. Earlier pages may still contain records. |
| `cancelled` | Save accepted records and mark the search interrupted. Check the deadline or cancellation request. |

## Reconcile each source

`Fetched` counts accepted records. `ReportedTotal` is an optional estimate or count from the source. A missing total means unknown. Avoid adding totals across overlapping indexes.

- **`complete`** — the adapter reported no more pages. Check `Notes` for source windows, filtering and dropped records.
- **`capped`** — a limit or paging problem stopped collection. An empty page with more results promised, or a repeated cursor, can stop a search below its cap.
- **`skipped`** — check the plan's `SkipReason`. The source was never searched.
- **`failed`** — inspect `Error.Code` and preserve records accepted before the failure.
- **`cancelled`** — record where the search stopped. A fresh run may see a changed index.

`BudgetExhausted` indicates that the shared record budget stopped a leg. Check `CapSource` for separate per-leg limits: `request`, `provider_ceiling` or `engine_ceiling`.

> **Example report:** “OpenAlex returned 60 records before reaching our limit. Crossref returned 32 and finished. Crossref searched free text without the review filter. We retained 92 source records for screening.” Avoid calling those 92 records distinct studies.

## Understand a record

Use `Provider` and `ProviderID` together as the source reference. Preserve `DOI`, `Title`, `Authors`, `Year`, `Abstract`, `Venue`, `Type` and `URL` where supplied. An absent year or abstract means the record lacks that information.

`OpenAccess` has three possible values: `true` (reported open), `false` (reported closed), or `null` (unknown). In Go, check for `nil` before dereferencing. Verify access and reuse rights separately.

For a bioRxiv preprint, `r.Metadata["biorxiv"]["published_doi"]` may point to a journal version. Check it against the preprint before linking them. `r.Metadata["biorxiv"]["license"]` carries the reported license. Missing keys yield an empty string. Search ingestion bounds metadata to four namespaces, eight fields each and 200 characters per value. Treat all source text as untrusted.

## Review duplicates

1. Within a leg, repeated source IDs and records without stable IDs are dropped with notes.
2. At completion, `Record.Key()` uses a normalized DOI when present. Otherwise it uses a folded title and year. A missing year weakens this comparison. A record with a DOI and one without it can escape matching.
3. Later matches remain in `result.Records` with `Duplicate` and `DuplicateOf`. `DuplicateCount` counts flagged records. The first occurrence follows plan order; it has no quality preference.

Review matches before merging. Two reports from a single study can have different DOIs. Keep screening decisions separate from source identity.

## Showing progress

Replace `engine.Run` in the quickstart with:

```go
result := engine.RunWithProgress(ctx, plan, func(p discovery.Progress) {
    fmt.Printf("%s: +%d (%d accepted)\n", p.Provider, len(p.Records), p.Fetched)
})
```

`page` is emitted for each nonempty accepted page. `Fetched` is cumulative per source. Pages from different sources can interleave. Callbacks run synchronously, one at a time; return promptly and treat records as read-only. A page already fetched can arrive after cancellation. Use the final result for status and duplicate decisions.

## Troubleshooting

| Error code | Next action |
| --- | --- |
| `auth_required` | Check credentials and access permissions. |
| `rate_limited` | Pause, check shared quotas and respect retry guidance. |
| `temporary`, `network` | Check service availability, connectivity and deadlines before retrying. |
| `bad_request` | Check the query or identifier kind. |
| `not_found` | Verify the ID and try another suitable source. |
| `invalid_response`, `provider_error` | Record the source, code and time. Investigate before rerunning. |

**Next:** [Verify papers and follow citations →](citations.md)
