[Scholar Discovery](README.md) / Research workflows

# From a question to a screening list

“How are drones used to detect weeds?” can lead to a ten-minute reading list or a systematic review. Decide what you need to say about the search before choosing its limits.

| Goal | Suggested sources | Starting settings | Decision before sharing |
| --- | --- | --- | --- |
| Explore terminology | OpenAlex, Crossref | `Limit: 20`, `TotalLimit: 30` | Which terms should you add? |
| Rapid review | Two relevant indexes | `Limit: 150`, timed context | Which shortcuts affected coverage? |
| Scoping review | OpenAlex, Semantic Scholar, selected specialist indexes | `Limit: 500` for a pilot | Which sources and years need deeper retrieval? |
| Systematic review or meta-analysis | Protocol-defined list | `Strict: true`, explicit per-source limits | Did every required source run as approved? |
| Narrative review | OpenAlex, Semantic Scholar | 3–10 seeds, one citation hop | Why were those seeds chosen? |
| Umbrella review | OpenAlex, PubMed for health topics | `Types: []string{"review"}`, `Strict: true` | Which items meet your review definition? |
| Bibliometric map | OpenAlex, Crossref | One run per year and source | Can you explain missing and overlapping records? |
| Preprint watch | arXiv or bioRxiv | Narrow date window, `Limit: 100` | Is there a newer or published version? |

These settings are examples. Choose sources and stopping rules with your research team. A pilot limit gives you a sample for testing the strategy.

## Exploration and rapid reviews

Start with the [quickstart](start.md). Read titles across sources, collect unfamiliar synonyms and revise the concepts. For a grant or narrative overview, save a few key papers and [follow their references](citations.md).

For a rapid review, write down the time limit, omitted sources and date restrictions before running. If a deadline interrupts the search, list the incomplete sources alongside the findings.

## Scoping and bibliometric reviews

For a scoping review, group synonyms by population, concept and context where useful. Test whether each group excludes known relevant papers. Leave access unrestricted when you want to map the whole topic.

For a bibliometric map, run each year separately. Save the year, provider, accepted count, reported total and warnings. Resolve duplicate candidates before counting publications. Use a separate “unknown” group for missing venues or years. The common record has no language field; obtain language data separately before charting it.

## Systematic reviews

### 1. Agree on the search

Choose required indexes, eligible dates, screening rules and known relevant papers. Test the search against those papers. For example, a clinical team investigating remote monitoring for hypertension could start with:

```go
req := discovery.Request{
    Purpose: discovery.PurposeRecall,
    Providers: []string{"pubmed", "openalex"},
    Strict: true,
    Limit: 10000,
    PageSize: 100,
    Query: discovery.Query{
        Concepts: []discovery.Concept{
            {Terms: []string{"hypertension", "high blood pressure"}},
            {Terms: []string{"remote monitoring", "telemonitoring"}},
        },
    },
}
```

Avoid requiring an outcome phrase unless the protocol calls for it. Relevant studies may describe outcomes differently. If language is a screening criterion, verify it during screening using appropriate source material. PubMed cannot apply the portable language restriction.

### 2. Approve the translation

Run `engine.Plan(req)`. Stop on errors, skipped required sources, missing concepts or unacceptable changes in the notes. Even strict planning permits structural differences. If the protocol requires MeSH, proximity searching or another database-specific strategy, perform and document that search separately.

### 3. Reconcile retrieval

Save the original request, approved plan, source versions from `engine.Providers()`, run times and final result. Review every [leg status](results.md). Check **why** a search stopped before changing its limits:

- **Record ceiling:** Try smaller nonoverlapping publication-year windows and save each plan. Check for undated records and date differences across sources. Document any year that still exceeds the ceiling.
- **Engine runtime:** Review pacing and [deadline settings](configuration.md#timeouts-and-retries). A larger record allowance alone will not extend the search.
- **Repeated pages or no accepted records:** Check source notes and verify the search against known papers. Save the gap in your log even if other sources finished.

### 4. Hand off to screening

Preserve original source records. Review duplicate candidates, link related reports and record every exclusion separately. For meta-analysis, verify study identity and extract outcomes from the eligible reports. A record count cannot tell you how many independent studies contributed data.

Use a log like this for each search:

```text
Source and date:
Concepts and translated parameters:
Applied restrictions / missing restrictions / changes approved:
Accepted records / reported total / stopping reason:
Follow-up searches and remaining gaps:
```

## Umbrella and narrative reviews

For an umbrella review, verify the methods of each candidate review. Use backward citations to compare included studies and forward citations to find updates. Record primary studies shared by multiple reviews before combining evidence.

For a narrative review, record why each seed mattered and which direction you followed. A citation can support, challenge or simply mention a paper. Read the citing passage before describing its meaning.

## Living reviews and alerts

Schedule repeat searches in your application. Keep the approved request and compare each new plan with the previous one. A changed year window should produce a different plan; log the reason. The same plan can return different papers as indexes change.

Compare `Provider` plus `ProviderID` across runs, then inspect DOI matches, changed metadata and possible versions. For bioRxiv, watch `published_doi` even on previously seen preprints. Keep an overlap between search windows to catch late indexing. Screen the new and changed candidates, and report any failed source before announcing “no updates.”

**Next:** [Agent instructions →](agents.md)
