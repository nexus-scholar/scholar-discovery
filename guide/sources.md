[Scholar Discovery](README.md) / Searching

# Choose your sources

Start with the collection that fits your question. Add a second source when you can say what it contributes.

| Source key | Reach for it when… | Check before you run |
| --- | --- | --- |
| `openalex` | You need a multidisciplinary search, language filters or a citation trail. | Title and abstract search sends your Boolean grouping; verify it against known papers. |
| `crossref` | You have a DOI or want a broad free-text search. | Groups become a single list of terms. Look for extra matches outside your intended intersection. |
| `semanticscholar` | You want to follow citations or find highly cited papers. | Bulk search strips some operator characters. An open-access request requires a public PDF. |
| `arxiv` | You are tracking technical preprints. | Years use submission dates locally. Check notes for phrases dropped to fit the 500-character search budget. |
| `pubmed` | You need biomedical literature or have a PMID. | Terms search title, abstract and author keywords (`[tiab]`). Dates use publication date (`[dp]`). Verify any required controlled vocabulary separately. |
| `biorxiv` | You want life-science preprints and links to published versions. | A date-window scan matches titles and abstracts locally. Choose a narrow window. |

## Select sources

Omitting `Providers` selects the first five built-ins. To include bioRxiv, **list every source you want**. An explicit list replaces the defaults. Use up to eight unique registered keys, including any custom sources.

```go
req.Providers = []string{"pubmed", "openalex", "biorxiv"}
```

`engine.Providers()` lists registered sources without contacting them. Read `Available`, `DisabledReason`, `Credential` and `Capabilities` before offering a choice. Availability describes configuration; a live request may still fail.

## Compare filters

| Source | Years | Language | Open access | Supported type requests |
| --- | --- | --- | --- | --- |
| OpenAlex | Publication | Yes | OA status | All six |
| Crossref | Publication | No | No | article, book, dataset, dissertation |
| Semantic Scholar | Publication | No | Public PDF | article, book, dataset, review |
| arXiv | Submission, local | No | All records | preprint |
| PubMed | Publication | No | No | article, dataset, preprint, review |
| bioRxiv | Posting window | No | All records | preprint |

For example, `Types: []string{"article", "review"}` asks for either type. Crossref cannot represent the whole list, so it omits the type restriction. Read the plan before counting reviews. Source classifications vary: an `article` request can map to a journal article specifically.

## Compare ranking

| Source | `newest` | `most_cited` | `relevance` |
| --- | --- | --- | --- |
| OpenAlex | Publication date | Citation count | Relevance score |
| Crossref | Unavailable with cursor paging | Reference count from citing works | Relevance |
| Semantic Scholar | Publication date | Citation count | Unavailable in bulk search |
| arXiv | Submission date | Unavailable | Source default |
| PubMed | Publication date | Unavailable | Source default |
| bioRxiv | Unavailable | Unavailable | Scan order |

Sorting applies **within each source**. Final records follow plan order, then source page order. For a combined timeline, sort records in your application and keep unknown years visible. Citation counts vary by index; a high rank alone says little about study quality.

PubMed keeps each page in ESearch order, including when EFetch mixes books and journal articles. Details with unrequested PMIDs follow the ranked records.

**Next:** [Configure live access →](configuration.md)
