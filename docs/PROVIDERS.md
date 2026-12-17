# Provider capabilities, credentials, and limitations

This document describes the six built-in providers as the code implements
them. The capability values are the `discovery.Capabilities` values reported
by each adapter's `Describe()`; the translation disclosures are the
`Applied` / `Unapplied` / `Notes` values each adapter's `Translate()` returns
for a query with concepts, a year range, languages, and open access
requested. It is a snapshot of adapter behavior, not an upstream quota
guarantee: always prefer a live descriptor and plan over this table if they
disagree.

`providers.New` registers the providers in the order OpenAlex, Crossref,
Semantic Scholar, arXiv, PubMed, bioRxiv. The first five are the default
set; bioRxiv is registered but opt-in (see below). All six report the same
purposes: `harvest`, `exploratory`, and `recall`. Live access is controlled
by `providers.Config.Live` (or an adapter's `Enabled` field); when disabled
a descriptor reports `available: false` with a disabled reason, and planning
skips the leg.

## Capability matrix

`✓` means the corresponding `Capabilities` field is `true`, `—` means
`false`. The field names are the JSON names in `discovery.Capabilities`.

| Capability | OpenAlex | Crossref | Semantic Scholar | arXiv | PubMed | bioRxiv |
| --- | :---: | :---: | :---: | :---: | :---: | :---: |
| `search` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `boolean_operators` | ✓ | — | ✓ | ✓ | ✓ | — |
| `fielded_search` | ✓ | — | — | ✓ | ✓ | — |
| `year_range` | ✓ | ✓ | ✓ | — | ✓ | ✓ |
| `language_filter` | ✓ | — | — | — | — | — |
| `open_access_filter` | ✓ | — | ✓ | ✓ | — | ✓ |
| `cursor_paging` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `resolve_by_doi` | ✓ | ✓ | ✓ | — | ✓ | ✓ |
| `resolve_by_id` | ✓ | — | — | ✓ | ✓ | ✓ |
| `references` | ✓ | — | ✓ | — | — | — |
| `citations` | ✓ | — | ✓ | — | — | — |
| `max_page_size` | 100 | 100 | 1,000 | 2,000 | 200 | 900 |
| `max_records` | 10,000 | 10,000 | 10,000 | 10,000 | 10,000 | 900 |

Reading the matrix carefully:

- `max_records` is 10,000 (`discovery.GlobalCeiling`) for every provider
  except bioRxiv. That is the declared engine ceiling, not an upstream
  total; an adapter's `Fetch` may stop earlier (see per-provider caps), and
  the engine may lower a leg further based on the request limit or its own
  ceiling.
- `cursor_paging` is `true` everywhere, but the mechanism differs:
  OpenAlex, Crossref, and Semantic Scholar use provider tokens; arXiv,
  PubMed, and bioRxiv use numeric offsets over the result set or window.
- `references` / `citations` are `true` only for OpenAlex and Semantic
  Scholar, which implement the optional citation provider interface.
- A `—` does not always mean the constraint is ignored. arXiv
  (`year_range: —`) and bioRxiv (`boolean_operators` / `fielded_search: —`)
  apply some constraints locally after retrieval instead of sending them to
  the provider. The translation notes in each subsection say which.

## Credentials and request pacing

`providers.New` gives each provider its own local throttle. The defaults
below are the minimum interval between requests for that provider in one
process; they are not coordinated across processes. Override them with
`providers.Config.Intervals` (a zero value disables the local throttle for
that provider). The factory copies the caller's HTTP client per provider
(never mutating the original), defaulting to a 20s timeout when no client
is supplied, or the `providers.Config.Timeout` value when set.

| Provider | Descriptor `credential` | Default interval |
| --- | --- | --- |
| OpenAlex | `keyless_shared_budget` without a key, `present` with one | 250ms |
| Crossref | `not_required` | 250ms |
| Semantic Scholar | `not_required` without a key, `present` with one | 1s |
| arXiv | `not_required` | 3s |
| PubMed | `not_required` without a key, `present` with one | 333ms |
| bioRxiv | `not_required` | 333ms |

Credential values are looked up, never stored in the descriptor: a key
lookup returning a non-empty string reports `present`. There is no
descriptor value for "optional but recommended" — Semantic Scholar reports
`not_required` keyless even though the README recommends a key because the
shared keyless pool throttles with HTTP 429 responses.

Per-provider notes on the defaults, as configured in `providers.go`:

- **OpenAlex (250ms):** paced against OpenAlex's documented polite pool.
  Without a key, requests share a small daily budget across the caller's
  IP (the README quotes $0.10/day keyless and $1/day with a free key);
  the adapter does not enforce a dollar budget, it only reports
  `keyless_shared_budget` vs `present`.
- **Crossref (250ms):** Crossref publishes no hard rate; 250ms stays well
  inside polite use. No API key; an optional contact email lookup is sent
  as the `mailto` parameter when configured, but the descriptor does not
  reflect it.
- **Semantic Scholar (1s):** the shared pool serves about one request per
  second. A configured key is sent as the `x-api-key` header.
- **arXiv (3s):** arXiv asks callers to leave three seconds between API
  requests.
- **PubMed (333ms):** NCBI allows 3 requests per second per IP without a
  key (10 per second with one). The default pacing stays at the keyless
  333ms interval even when a key is configured; override `Intervals` to
  use the higher allowance. A configured key is sent as `api_key`.
- **bioRxiv (333ms):** bioRxiv documents no rate limit; 333ms paces the
  multi-page local-filter scans described below.

## OpenAlex (`openalex`, `openalex-v1`)

Default provider. Credential: `keyless_shared_budget` with no key,
`present` when the `OpenAlexAPIKey` lookup returns a value; a present key
is sent as the `api_key` query parameter. The adapter never sends contact
details.

Translation of a concepts + year + language + open-access query:

- **Applied:** `title_and_abstract_search`, `from_year`, `to_year`,
  `languages`, `open_access`. The boolean expression is sent verbatim as
  the `title_and_abstract.search:` filter value (word and phrase matching
  inside title and abstract), alongside `from_publication_date:`,
  `to_publication_date:`, `language:` (pipe-joined codes), and
  `is_oa:true` filters.
- **Unapplied:** none for this query shape.
- **Caveat in the plan notes:** the approved boolean grouping is sent
  verbatim but is not independently verified by OpenAlex.

Paging uses the `meta.next_cursor` token (starting from `*`).
`MaxPageSize` is 100. Resolve by DOI (via the DOI path on `/works/`) or by
OpenAlex ID (`resolve_by_id: ✓`); when both are supplied the DOI takes
precedence. References and citations are implemented: backward pages
hydrate `referenced_works` in batches of 50 IDs, forward (citing) pages
cap `per-page` at 100.

## Crossref (`crossref`, `crossref-v1`)

Default provider. Credential is always `not_required`; there is no key
configuration. An optional contact email may be sent as `mailto` (an
additional parameter rebuilt on every request), which the descriptor does
not report.

Translation of the same query shape:

- **Applied:** `free_text`, `from_year`, `to_year`. The whole query becomes
  one deduplicated, space-joined free-text `query` parameter, with
  `from-pub-date:` / `until-pub-date:` filters.
- **Unapplied:** `boolean_operators` and `fielded_search` (always — the
  approved boolean structure is recorded in the plan but not sent), plus
  `languages` and `open_access` when requested.
- **Caveats in the plan notes:** Crossref cannot filter by language or for
  open access; for open access it makes no access claim for its records
  (the record's open-access field stays unknown rather than false).

Paging follows Crossref's cursor rules: the first request sends
`cursor=*`, every follow-up resends the full parameter set with that
page's `next-cursor`, and no sort is ever sent. `MaxPageSize` is 100
(`rows`). Resolve is by DOI only (`resolve_by_id: —`); a ProviderID-only
lookup is rejected. References and citations are not supported.

## Semantic Scholar (`semanticscholar`, `semantic-scholar-v1`)

Default provider. Credential: `not_required` without a key, `present`
when the `SemanticScholarAPIKey` lookup returns a value (sent as the
`x-api-key` header).

Translation of the same query shape:

- **Applied:** `boolean_operators`, `title_and_abstract_search`,
  `from_year`, `to_year`, `open_access`. The query is rendered in the bulk
  match language (`+` joins AND, `|` joins OR, quoted runs are phrases)
  against title and abstract; the year range becomes a single `year`
  parameter such as `2020-2024`.
- **Unapplied:** `languages` — Semantic Scholar cannot filter by language;
  the requested languages remain plan metadata.
- **Caveats in the plan notes:** characters the bulk match language treats
  as operators (`+ - * ~`) are stripped from terms, and this is disclosed
  when it happens. The bulk endpoint has no page-size parameter, and each
  call returns up to 1,000 papers, so `max_page_size: 1000` describes the
  bulk page, not a request parameter; the run cap bounds collection.
  The open-access filter is the bare `openAccessPdf` parameter: it keeps
  only papers with a public PDF, so open-access papers without a public
  PDF may be excluded.

Paging uses the bulk endpoint's `token` cursor. Resolve is by DOI only
(`resolve_by_id: —`) for known-item lookup. References and citations are
implemented over `references` / `citations` lists with limit/offset paging
whose reads are always reported as bounded/capped: the adapter stops
before `offset + limit >= 10000` (last reachable offset 9,999), caps a
citation page at 1,000, and applies a requested citation year window
locally — records without a year are kept and reported as unverified
rather than dropped. A citation seed may be a provider ID even though
search-level `resolve_by_id` is `—`.

## arXiv (`arxiv`, `arxiv-v1`)

Default provider. Credential is always `not_required`; there is no key.

Translation of the same query shape:

- **Applied:** `boolean_operators`, `fielded_search`,
  `title_and_abstract_search`, `open_access`. Each term is sent as a
  `(ti:"term" OR abs:"term")` clause; concepts are joined with AND and
  each concept's own operator joins its terms; `-`-prefixed terms are
  collected into a parenthesized `ANDNOT` guard after the positive
  expression.
- **Unapplied:** `year_range` and `languages`. Languages are not filterable.
  For years, arXiv has no publication-year filter: the bounds travel in
  the plan as local parameters (never sent to arXiv) and are applied
  locally to each record's submission year — so `year_range: —` here
  means "no provider-side year filter", not "years ignored", and no
  provider total is reported while the local filter is active.
- **Open access** is reported applied but needs no parameter: every arXiv
  record is open access.

Caps and paging: paging is by `start` offset (the descriptor's
`cursor_paging: ✓` refers to the engine cursor, which carries the
offset). A single slice is capped at `max_page_size` 2,000, a query serves
at most 30,000 results (with a warning when paging stops at that cap), and
the translated `search_query` is kept within a client-side 500-character
budget — trailing phrases that do not fit are dropped and named in the
plan notes. While the local year filter is thinning results, one `Fetch`
scans at most 30 provider pages before returning a partial page with a
warning. Resolve is by arXiv ID only (`resolve_by_doi: —`) via `id_list`;
a DOI-only lookup is rejected explicitly, and when both identifiers are
supplied the arXiv ID wins. References and citations are not supported.

## PubMed (`pubmed`, `pubmed-v1`)

Default provider. Credential: `not_required` without a key, `present`
when the `PubMedAPIKey` lookup returns a value (sent as `api_key` on
ESearch and EFetch). The adapter also sends an E-utilities `tool` name
(default `NexusScholar`) and an optional contact email; NCBI expects both
to be registered values, and applications using `pubmed.Config` directly
should configure their own. The descriptor does not reflect tool or email.

Translation of the same query shape:

- **Applied:** `boolean_operators`, `fielded_search`,
  `title_and_abstract_search`, `from_year`, `to_year`. Every term is
  scoped with `[tiab]` (title, abstract, and author keywords) and keeps
  its concept's AND/OR grouping in parentheses; `-`-prefixed terms become
  a `NOT` guard; field-tag syntax in terms is stripped so a term cannot
  carry its own scope. The year range is sent as a publication-date clause
  such as `2020:2024[dp]` (print and electronic dates); a one-sided range
  is padded with `1000` or `3000`.
- **Unapplied:** `languages` and `open_access`. PubMed indexes languages
  with its own three-letter values, so ISO codes are not mapped and remain
  plan metadata. There is no open-access filter and no access claim is
  made for PubMed records.
- **Caveats in the plan notes:** multi-word terms are sent as quoted
  phrases, which PubMed may split if it does not recognize the phrase;
  bare stop words may be ignored by PubMed.

Each page takes two calls (ESearch for PMIDs and a total, then EFetch for
details) and pages by `retstart` offset, so results can repeat or shift
between pages; `max_page_size` is 200. ESearch serves at most 10,000
results per query — one `Fetch` at that cap returns a warning and stops —
which coincides with, but is independent of, the declared `max_records`
of 10,000. Resolve supports both DOI (via an `[doi]` ESearch, first match)
and PMID (`resolve_by_id` requires a numeric PMID, with `pmid:`/URL
prefixes normalized); a supplied DOI takes precedence. References and
citations are not supported.

## bioRxiv (`biorxiv`, `biorxiv-v1`)

Opt-in provider: it is registered like the others but excluded from the
default plan (`OptIn: true`). Name it explicitly to search it. Credential
is always `not_required`; there is no key. Its purposes are the same three
as every other provider.

Unlike the other adapters, bioRxiv has no search index. Translation of the
same query shape:

- **Applied:** `local_title_abstract_filter`, `from_year`, `to_year`,
  `open_access`. The year range becomes the `from`/`to` date window in the
  details endpoint path (an unbounded start clamps to the 2013 archive
  start and an unbounded end to 2100-12-31). The concepts travel in the
  plan as local parameters and are matched locally against each
  preprint's title and abstract with case-insensitive word matching:
  concepts AND together, each concept follows its own AND/OR operator,
  and `-`-prefixed terms exclude matches.
- **Unapplied:** `boolean_operators` and `fielded_search` at the provider
  (it has neither — the operators above exist only in the local matcher),
  plus `languages` when requested.
- **Open access** needs no parameter because every bioRxiv preprint is
  open access.
- **Caveats in the plan notes:** no provider total is reported as a match
  count — the API's window total counts every preprint in the date window
  — and paging by numeric cursor over the window can shift as new
  preprints are posted.

Caps and paging: the API serves a fixed 30 records per page, and one
`Fetch` scans at most 30 such pages (`pageBudget`) before returning a
partial page with `HasMore` set and a warning. That 30 × 30 budget is
exactly why the descriptor declares both `max_page_size` and `max_records`
as 900: it is an honest per-fetch scan ceiling, not the size of the
archive, and an unbounded year window will not be fully covered by one
fetch. Resolve supports DOI lookups (returning the newest posted version);
despite `resolve_by_id: ✓`, a ProviderID lookup is normalized (content-URL
prefixes and version suffixes stripped) and then treated as a DOI — there
is no separate bioRxiv native-ID lookup. References and citations are not
supported.
