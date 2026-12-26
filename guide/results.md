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
- **`capped`** — read `Notes` for the stopping reason. An engine timeout, repeated cursor, empty page with more promised, or successive pages with no accepted records can stop a search below its record cap.
- **`skipped`** — check the plan's `SkipReason`. The source was never searched.
- **`failed`** — inspect `Error.Code` and preserve records accepted before the failure.
- **`cancelled`** — record where the search stopped. A fresh run may see a changed index.

`BudgetExhausted` is true only when the run consumed its entire `TotalLimit` and a leg wanted more. With a limit of 25, receiving exactly 25 records can still mean `false` if all sources ended naturally. A runtime cap alone leaves it false. Check `CapSource` for separate per-leg limits: `request`, `provider_ceiling` or `engine_ceiling`.

> **Example report:** “OpenAlex returned 60 records before reaching our limit. Crossref returned 32 and finished. Crossref searched free text without the review filter. We retained 92 source records for screening.” Avoid calling those 92 records distinct studies.

## Understand a record

Use `Provider` and `ProviderID` together as the source reference. Preserve `DOI`, `Title`, `Authors`, `Year`, `Abstract`, `Venue`, `Type` and `URL` where supplied. An absent year or abstract means the record lacks that information.

`OpenAccess` has three possible values: `true` (reported open), `false` (reported closed), or `null` (unknown). In Go, check for `nil` before dereferencing. Verify access and reuse rights separately.

`Type` uses the source's own vocabulary. A search for `article` can return `journal-article`. Preserve unfamiliar labels when exporting results.

For a bioRxiv preprint, `r.Metadata["biorxiv"]["published_doi"]` may point to a journal version. Check it against the preprint before linking them. `r.Metadata["biorxiv"]["license"]` carries the reported license. Missing keys yield an empty string.

### Record size limits

Search and `Engine.Resolve` clean record text and limit retained fields. Check leg notes for truncation and consult the source before quoting an abstract or exporting a long author list.

| Field | Maximum retained |
| --- | --- |
| Abstract | 65,536 characters |
| Title, venue, type, URL, DOI, provider ID | 2,000 characters each |
| Authors | 200 names, 500 characters each |
| Metadata | 4 namespaces, 8 fields per namespace, 100 characters per key and 200 per value |

Character limits count Unicode code points. The metadata limits also apply to built-in citation reads. Missing abstracts can reflect source omissions or reconstruction limits. Treat source text as untrusted. The engine screens URL schemes; validate the destination separately before following or displaying a link.

## Recognize synthetic identifiers

When both the native identifier and DOI are missing, Crossref, Semantic Scholar, arXiv, PubMed and bioRxiv can supply a `ProviderID` beginning with `synthetic:sha256:`. A usable title containing a letter or digit is required. Search notes disclose synthetic IDs and distinguish repeated fingerprints from repeated source identifiers.

The fingerprint covers the mapped record before engine cleanup and size limits. Same-title records with different authors or years survive independently. Identical mapped records still count once per source, even when the original items differed in fields the adapter did not retain. A metadata change can produce a different fingerprint. Never use it for provider lookup or as proof of work identity.

Earlier releases through v0.1.0 used title-only fallbacks. Keep old IDs with their original runs. Avoid joining them to new fingerprints by title. Native IDs and DOI fallbacks are unchanged. Crossref and Semantic Scholar no longer assign a prefix alone to an item with no ID, DOI or usable title.

## Review duplicates

1. Within a leg, the registered search source determines `Provider`. The engine notes conflicting source labels, clears incoming duplicate hints and drops missing or repeated IDs with notes. Repeats can occur on one page or across pages.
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

Each `page` event contains a nonempty group of accepted records. For example, with `PageSize: 10`, a source response containing 23 usable records can yield callbacks of 10, 10 and 3, with `Fetched` values of 10, 20 and 23. The engine drains the buffered response before fetching more. Never count callbacks as network requests.

Events stay in order within a source and can interleave across sources. Each callback receives an independent copy. Callbacks run synchronously, one at a time per run. A blocked callback can delay other sources and cancellation. A callback panic fails its leg; inspect the final result for retained records, status and duplicate flags.

## Troubleshooting

| Error code | Next action |
| --- | --- |
| `auth_required` | Check credentials and access permissions. |
| `rate_limited` | Pause, check shared quotas and respect retry guidance. |
| `temporary`, `network` | Check service availability, connectivity and deadlines before retrying. |
| `bad_request` | Check the query, identifier kind or [redirect policy](configuration.md#custom-endpoints-and-redirects). |
| `not_found` | Verify the ID and try another suitable source. |
| `invalid_response`, `provider_error` | Record the source, code and time. Investigate before rerunning. |

**Next:** [Verify papers and follow citations →](citations.md)
