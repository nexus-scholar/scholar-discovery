[Scholar Discovery](README.md) / Evidence

# Verify a paper and follow citations

If you already have a DOI, start with a lookup. If you want to know how the paper influenced later work, follow its forward citations.

## Find one paper

With the engine and context from the [quickstart](start.md), supply one identifier:

```go
id := discovery.Identifier{ProviderID: "1706.03762"}
paper, err := engine.Resolve(ctx, "arxiv", id)
if err != nil {
    log.Fatal(err)
}
fmt.Println(paper.Title, paper.DOI, paper.URL)
```

| Source | `Identifier.DOI` | `Identifier.ProviderID` |
| --- | --- | --- |
| OpenAlex | Yes | OpenAlex work ID |
| Crossref | Yes | Unsupported |
| Semantic Scholar | Yes | Unsupported for `Resolve` |
| arXiv | Unsupported | arXiv ID |
| PubMed | Yes | Numeric PMID |
| bioRxiv | Yes | DOI or content URL; lookup returns the latest posted version |

Compare the returned title, authors and year with your reference. `Resolve` applies [record size limits](results.md#record-size-limits) silently because a lookup has no search leg to carry notes. `bad_request` can mean the source cannot use that kind of identifier. `not_found` means the lookup found no record there.

## Follow a citation trail

- **Backward:** What did the seed paper cite? Use `discovery.DirectionBackward`.
- **Forward:** Which papers cite the seed? Use `discovery.DirectionForward`.

OpenAlex and Semantic Scholar support both directions. Use a DOI across sources or a provider ID within its own source. Semantic Scholar accepts a paper ID for citation reads even though its single-record lookup requires a DOI.

### Read up to three pages

Add this helper to the quickstart program. Pass a verified DOI, for example `trace(ctx, engine, paper.DOI)` when `paper.DOI` is nonempty. The helper prints a trail for one seed and one direction.

```go
func trace(ctx context.Context, engine *discovery.Engine, doi string) error {
    req := discovery.CitationRequest{
        Seed: discovery.Identifier{DOI: doi},
        Direction: discovery.DirectionForward,
    }
    legs, err := engine.PlanCitations(req, []string{"openalex"})
    if err != nil {
        return err
    }
    leg := legs[0]
    if leg.Skipped {
        return fmt.Errorf("skipped: %s", leg.SkipReason)
    }
    source, ok := engine.Registry.Provider(leg.Provider)
    if !ok {
        return fmt.Errorf("missing source: %s", leg.Provider)
    }
    reader, ok := discovery.CitationSupport(source, req.Direction)
    if !ok {
        return fmt.Errorf("unsupported direction: %s", req.Direction)
    }
    cursor := discovery.Cursor{}
    for page := 0; page < 3; page++ {
        batch, err := reader.CitationPage(ctx, req, cursor, 50)
        if err != nil {
            return err
        }
        fmt.Println(batch.Direction, batch.Bounded, batch.Capped, batch.Warnings)
        for _, edge := range batch.Edges {
            fmt.Println(edge.From, edge.To)
        }
        if !batch.HasMore {
            return nil
        }
        if batch.Next == cursor {
            return fmt.Errorf("citation cursor repeated")
        }
        cursor = batch.Next
    }
    return fmt.Errorf("page limit reached; more citations remain")
}
```

`PlanCitations` checks capabilities offline. Each `CitationPage` reads one page and may make several HTTP calls. Set separate limits for seeds, pages, depth and elapsed time. Search `TotalLimit`, `WithMaxRuntime` and search retries do not govern these calls. Built-in citation reads bound metadata; check all other fields before storing or displaying them.

## Interpret the trail

`From` is always the seed and `To` is the discovered paper. Store `Direction` with the edge so you can reconstruct who cited whom. `batch.Records` holds the corresponding papers.

OpenAlex reads up to 50 reference IDs or 100 citing works at a time. Semantic Scholar marks citation reads bounded and capped even on the last page. It applies `FromYear` and `ToYear` locally, keeping unknown years with a warning. Preserve `Warnings`, `Bounded` and `Capped` even when `HasMore` is false.

**Next:** [Choose a research workflow →](workflows.md)
