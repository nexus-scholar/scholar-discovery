# Provider research — December 2026

**Status:** Research notes, not a specification. Compiled 2026-12-17 from live API probes and the providers' current documentation. The goal is to decide what capabilities to surface and how to upgrade the built-in adapters. Nothing here is implemented until an issue is picked up.

All six adapters were re-tested live against their production APIs on 2026-12-17 using `providers.New(providers.Config{Live: true})`. Search (Plan → Run) worked for all six. Identifier resolution worked through `Engine.Resolve` for five providers; arXiv resolves only via a direct adapter call (blocked by the `ResolveByDOI` capability gate). Citation reads were verified only for OpenAlex (backward); the Semantic Scholar citation call returned HTTP 429 unauthenticated. These live results and provider policies are a 2026-12-17 snapshot and should be re-checked before driving decisions.

## Live test results (2026-12-17)

| Provider | Plan+Run | Resolve | Citations | Notes |
|---|---|---|---|---|
| OpenAlex | ✅ `capped 5/5` | ✅ DOI→W-ID | ✅ backward | New per-IP budget notice returned |
| Crossref | ✅ `capped 5/5` | ✅ DOI | — (not a capability) | `select` + cursor both work |
| Semantic Scholar | ✅ `capped 5/5` | ✅ DOI | ⚠️ HTTP 429 unauthenticated | Shared keyless pool throttled us |
| arXiv | ✅ `capped 5/5` | ⚠️ direct ID only (blocked via `Engine.Resolve`) | — | Atom feed intact |
| PubMed | ✅ `capped 5/5` | ✅ DOI→PMID | — | esearch/efetch intact |
| bioRxiv | ✅ `capped 5/5` | ✅ DOI | — | `total=nil` as designed |

## Critical finding: OpenAlex changed its budget model

Every OpenAlex response now carries:

> "No API key, so this request shares one free daily budget ($0.10) with everyone on your network's IP address. Get a free key with its own $1/day … POST https://api.openalex.org/api-keys"

- Without a key, all users on an IP share **$0.10/day** — too small for production use.
- A **free key = $1/day**, and keys can be **created programmatically** (`POST /api-keys`).
- Our adapter already supports `OpenAlexAPIKey`, so this is operational guidance and docs, not a code change — but the absence of a key should be surfaced.

## Per-provider findings

### OpenAlex (API v26.3.0)

- Live inventory from `/properties/works`: **235 property keys → 181 filter keys, 14 search keys, 144 group-by keys**.
- Adapter uses `title_and_abstract.search`, `from/to_publication_date`, `language`, `is_oa`, `cites:` — all still valid.
- `is_oa` is now an alias of `open_access.is_oa`; `cites:` is an alias of `referenced_works`. Both still accepted.
- New capabilities we do not expose: `semantic.search`, `topics.id`/`primary_topic.*` (**`concepts` is deprecated**), `has_content.pdf`, `has_ai_disclosure`, `study_designs.id`, `sustainable_development_goals.id`, `is_retracted`, `has_fulltext`, APC/funder/award filters, `countries_distinct_count`, `citation_normalized_percentile`, `fulltext.search`, and the paid `from_created_date`/`from_updated_date` sync filters.
- Docs: <https://developers.openalex.org/api-reference/works/list-works>, <https://help.openalex.org/api/filtering/>

### Crossref

- Live: `select=DOI,title,author,issued,abstract,container-title,type,URL` + cursor both verified.
- **Aug 2026 cursor change** (<https://community.crossref.org/t/changes-to-cursors-filtering-and-sorting-in-the-rest-api/16246>): cursors no longer expire, but (a) every cursor request must resend all original params, (b) the cursor value differs per page, and (c) cursors cannot be combined with sorting by `issued`/`published` (HTTP 400). Our adapter already rebuilds full params and reads `next-cursor` per page, so it is compatible — but this is undocumented and untested.
- No language or open-access filter exists (adapter's `Unapplied` disclosures are correct).
- Under-used: `type`, `has-abstract`, `has-references`, `has-orcid`, `funder`, `issn` filters; fielded `query.bibliographic`/`query.title`; `facet` aggregation.

### Semantic Scholar

- Live: bulk search + `year` filter verified; `total` returned as a JSON number (adapter's tolerant decoder handles both forms).
- Keyless pool is shared and unreliable — observed a live 429 on the citations call. A key's "introductory" rate is ~1 RPS, which matches `semanticScholarInterval = 1s`.
- Bulk filters not exposed: `publicationTypes`, `venue`, `minCitationCount`, `publicationDateOrYear`, `fieldsOfStudy`, `sort`.
- Citations/references use `offset`/`limit` with a 9999 offset ceiling — adapter handles this.
- Docs: <https://api.semanticscholar.org/api-docs/graph>

### arXiv

- Live: Atom feed verified. 1 req/3s (matches `arxivInterval = 3s`); `max_results` ≤ 2000; 30,000-result cap (matches constants).
- New this year: `sortBy` (`relevance`/`lastUpdatedDate`/`submittedDate`) and `sortOrder`.
- The only date filter is `submittedDate`; the adapter correctly applies year range **locally** on submission year and discloses it.
- Known wrinkle: `arxiv` implements `Resolver` but declares `ResolveByDOI:false`, so `Engine.Resolve` refuses it even though arXiv-ID lookup works (verified: `1706.03762` → "Attention Is All You Need").
- Docs: <https://info.arxiv.org/help/api/user-manual.html>

### PubMed

- Live: esearch (73,745 hits for "crispr") + efetch verified.
- Rate limit: 3 rps keyless, 10 rps with key. Adapter uses `pubmedInterval = 333ms` (3 rps) but has **no `api_key` support** — only `tool` + `email`.
- ESearch hard cap 10,000 (matches `maxRecords`). EFetch has no JSON for PubMed — adapter correctly uses XML.
- `tool` is hardcoded to `NexusScholar`; NCBI expects `tool`/`email` to be registered, and unregistered values can get an IP blocked.
- Docs: <https://ncbi.nlm.nih.gov/books/n/helpeutils/chapter4>

### bioRxiv

- Live: details + `?category=` both verified (e.g. `category=neuroscience`).
- `?category=` subject filter works but the adapter ignores categories.
- New endpoints: `/pubs/` (preprint → published-journal link), `/funder/` (ROR funder filter), and a medRxiv server variant (adapter hardcodes `biorxiv`).
- The `details` response includes `published` (journal DOI), `license`, and `author_corresponding` — the `Record` model drops all of these.
- Failures return HTTP 200 with `messages[0].status`; the adapter checks this correctly. `total`/`count_new_papers` are strings (handled).
- Docs: <https://api.biorxiv.org/>, <https://api.biorxiv.org/details/biorxiv/help>

## Capability matrix (as of 2026-12-17)

| Capability | OpenAlex | Crossref | Sem. Scholar | arXiv | PubMed | bioRxiv |
|---|:-:|:-:|:-:|:-:|:-:|:-:|
| Boolean search | ✅ | ⚠️ free-text | ✅ (+ - \| "") | ✅ | ✅ | ⚠️ local only |
| Fielded search | ✅ | ⚠️ query.bib | ✅ | ✅ | ✅ | ❌ |
| Year range | ✅ | ✅ | ✅ | ⚠️ local | ✅ | ✅ |
| Language filter | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| Open-access filter | ✅ | ❌ | ✅ (PDF) | ✅ (all OA) | ❌ | ✅ (all OA) |
| Cursor paging | ✅ | ✅ | ✅ token | ✅ offset | ✅ offset | ✅ cursor |
| Resolve by DOI | ✅ | ✅ | ✅ | ❌ (ID only) | ✅ | ✅ |
| References / citations | ✅ / ✅ | ❌ | ✅ / ✅ | ❌ | ❌ | ❌ |
| Rate limit (base) | $ budget | ~polite | 1 rps keyed | 1/3s | 3/s (10 key) | none stated |

## Prioritized upgrade recommendations

1. **OpenAlex `api_key` + budget docs** (urgent — the shared $0.10/day budget breaks users without a key).
2. **PubMed `api_key`** (small change, unlocks 3→10 rps) + register a real `tool`/`email`.
3. **bioRxiv `?category=` filter + capture `published`/`license`** (cheap, immediately useful).
4. **arXiv `ResolveByID` capability fix** (correctness; unblocks `Engine.Resolve` for arXiv IDs).
5. **Crossref cursor-change regression test + doc note** (we are already compatible, but it is undocumented).
6. **OpenAlex `select=` projection + richer filters** (`type`, `has_abstract`, `has_content.pdf`, `topics.id`).
7. **Semantic Scholar `publicationTypes`/`venue`/`sort`** + key guidance.
8. Later: OpenAlex `semantic.search`, bioRxiv `/pubs/` + `/funder/`, PubMed History server.
