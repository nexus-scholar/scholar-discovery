[Scholar Discovery](README.md) / Searching

# Build a query

Write one concept for each idea the paper should cover. Put alternative names for that idea together.

| Question | Concepts | Search text |
| --- | --- | --- |
| Either term for a drone | One group: drone, UAV | `drone OR UAV` |
| Drones used in agriculture | Two groups: drone or UAV; agriculture | `(drone OR UAV) AND agriculture` |
| Both sensors required | One group with `Operator: "AND"` | `radar AND lidar` |

Keep a phrase such as `weed detection` in one string. `Query.Boolean()` adds quotes around phrases. A single group containing `machine learning` and `agriculture` matches **either** idea by default.

## Add filters

Use this query in the [quickstart](start.md) to look for recent English-language reviews with open access on OpenAlex:

```go
from, to := 2020, 2025
q := discovery.Query{
    Concepts: []discovery.Concept{
        {Terms: []string{"drone", "UAV"}},
        {Terms: []string{"weed detection", "weed mapping"}},
    },
    FromYear: &from, ToYear: &to,
    Languages: []string{"en"},
    OpenAccess: true,
    Types: []string{"review"},
    Sort: "newest",
}
```

| Field | Accepted values | If omitted |
| --- | --- | --- |
| `Concepts` | 1–25 groups, 1–25 nonempty UTF-8 terms per group, up to 500 characters each | Required |
| `Operator` | `AND` or `OR` within a group | `OR`; separate groups always join with `AND` |
| `FromYear`, `ToYear` | Inclusive years 1800–2100, earliest first | That end is open |
| `Languages` | Language codes such as `en`, `fr` | All languages |
| `OpenAccess` | `true` requests accessible works | No access restriction; `false` also leaves it unrestricted |
| `Types` | `article`, `book`, `dataset`, `dissertation`, `preprint`, `review` | All types |
| `Sort` | `relevance`, `newest`, `most_cited` | Source default |

Planning trims and lowercases language codes, types and sort, and removes duplicate languages and types. Keep terms free of field tags and Boolean punctuation. Sources may strip symbols, shorten long expressions or interpret a leading minus as an exclusion. Check the translated text, especially for technical names such as `C++`.

## Checking a plan

`engine.Plan(req)` returns a plan and an error. **Stop on any error.** A `*discovery.Invalid` names the field to correct. On success, check each entry in `plan.Legs`:

1. **Will it run?** `Skipped` and `SkipReason` explain unavailable sources and translation failures.
2. **What will it search?** Compare `Translated.Query` and `Params` with the intended concepts. `QueryText` alone omits filters.
3. **What changed?** Read `Applied`, `Unapplied` and `Notes` together. A local filter can appear as unapplied at the source.
4. **How much can it return?** Check `Cap`, `CapSource` and `PageSize` against your [limits](configuration.md#setting-limits).

### Require supported filters

Set `Strict: true` on `discovery.Request` to reject plans when a participating source reports a requested year bound or range, language, access, type, `newest` or `most_cited` as unapplied. For example, requesting English on OpenAlex and PubMed fails strict planning because PubMed cannot apply `languages`. The returned plan explains the refusal. Use it for diagnosis only.

Leaving `Sort` empty uses the source default. `discovery.SortRelevance` asks for relevance explicitly where supported. Strict planning permits either choice even when relevance is unavailable. If ranking is essential, check the [source ranking table](sources.md#compare-ranking) and translation notes.

| Situation | Default planning | Strict planning |
| --- | --- | --- |
| Crossref cannot restrict to reviews | Disclose and continue | Refuse |
| arXiv applies years locally and reports `year_range` unapplied | Disclose and continue | Refuse |
| Crossref flattens Boolean groups | Disclose and continue | Disclose and continue |
| A selected source is disabled | Skip with a reason | Skip with a reason |

> **Protocol check:** A successful strict plan can still skip a required source, change a phrase or use a different ranking. Inspect each leg. Never retry a rejected plan with restrictions removed without approval.

### Label your search

`Purpose` is optional. Omit it to bypass purpose restrictions. Set `exploratory`, `recall` or `harvest` to identify intent and restrict participation to sources accepting that purpose. All six built-ins accept all three. Choose limits and strictness separately.

**Next:** [Compare sources →](sources.md)
