# Adapter contracts

Maintain one public [filter and sort matrix](../guide/sources.md), [identifier table](../guide/citations.md) and [pacing table](../guide/configuration.md). The rows below specify translation checks for adapter tests.

| Adapter | Type mapping to verify | Sort mapping to verify |
| --- | --- | --- |
| OpenAlex | All six tokens via `type` | `relevance_score`, `publication_date`, `cited_by_count` |
| Crossref | `article` → `journal-article`; book, dataset, dissertation | `relevance` or `is-referenced-by-count`; reject newest with cursors |
| Semantic Scholar | `publicationTypes`: JournalArticle, Book, Dataset, Review | `publicationDate:desc`, `citationCount:desc`; bulk relevance unapplied |
| arXiv | Only preprint, intrinsic | Newest via `submittedDate` descending; default relevance |
| PubMed | `[pt]`: Journal Article, Dataset, Preprint, Review | Newest via `pub_date`; default order for relevance |
| bioRxiv | Only preprint, intrinsic | Date-window scan; no sort parameter |

## Regression checks

- Assert both translation disclosures and actual request parameters with local HTTP fixtures. A mixed supported/unsupported type list must never silently narrow the search.
- Check `Strict` against requested `from_year`, `to_year`, `year_range`, `languages`, `open_access`, `types` and `sort`. Explicit relevance, structural approximations and skipped legs do not trigger refusal.
- Exercise page two: resend Crossref parameters, follow tokens for OpenAlex and Semantic Scholar, and advance offsets for the other three. Distinguish source totals from local matches.
- Check arXiv submission-year filtering and bioRxiv local matching with sparse results. A scan limit can stop collection below the record cap.
- Keep access unknown when absent. Verify bioRxiv `published_doi` and `license` with missing and sentinel values. Check metadata bounds in search, `Engine.Resolve` and built-in citation reads. Direct custom adapter calls require separate validation.
- Check both citation directions independently. OpenAlex resolves the seed before reading edges; Semantic Scholar retains unknown years with a warning when filtering locally.
