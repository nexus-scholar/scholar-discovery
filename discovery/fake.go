package discovery

import (
	"context"
	"strings"
)

// Fake is a deterministic in-memory provider. It performs no network access and
// exists so the engine, workspace persistence and HTTP surface can be tested
// and exercised offline.
//
// Configure every field before registering the Fake or starting a run, and
// do not mutate fields while a run is in flight: Fetch, CitationPage and
// Resolve read the fields without synchronization, so mid-run mutation is a
// data race the caller must prevent. Sharing one Fake across concurrent
// runs is safe only while its fields stay unchanged. Gate, when set, is
// received on before each Fetch/CitationPage returns: closing Gate
// broadcasts to every current and future waiter (a closed channel is always
// ready, so gated calls stay released permanently), while sending a single
// value releases only one waiter.
type Fake struct {
	Key          string
	Label        string
	Available    bool
	Disabled     string
	Capabilities Capabilities
	Records      []Record
	Warnings     []string
	Err          error
	Gate         <-chan struct{}
	// CitationPages scripts citation reads by direction. Each call returns the
	// page at Cursor.Offset, mirroring how Records pages Fetch. Records get the
	// fake provider key and a stable identifier when they do not carry one; a
	// page without scripted edges derives one seed-to-record edge per record.
	CitationPages map[string][]CitationBatch
	CitationErr   error
}

func NewFake(records ...Record) *Fake {
	return &Fake{
		Key:       "fake",
		Label:     "Deterministic fixture",
		Available: true,
		Capabilities: Capabilities{
			Search: true, BooleanOperators: true, YearRange: true, CursorPaging: true,
			ResolveByDOI: true, ResolveByID: true, References: true, Citations: true,
			MaxPageSize: MaxPageSize, MaxRecords: GlobalCeiling,
		},
		Records: records,
	}
}

func (f *Fake) Describe() Descriptor {
	capabilities := f.Capabilities
	if capabilities.MaxPageSize == 0 {
		capabilities.MaxPageSize = MaxPageSize
	}
	if capabilities.MaxRecords == 0 {
		capabilities.MaxRecords = GlobalCeiling
	}
	return Descriptor{
		Key: f.Key, Label: f.Label, Version: "fake-v1",
		Available: f.Available, DisabledReason: f.Disabled,
		Purposes:   []string{PurposeHarvest, PurposeExploratory, PurposeRecall},
		Credential: CredentialNotRequired, Capabilities: capabilities,
	}
}

func (f *Fake) Translate(q Query) (TranslatedQuery, error) {
	if err := q.Validate(); err != nil {
		return TranslatedQuery{}, err
	}
	translated := TranslatedQuery{
		Provider: f.Key,
		Query:    q.Boolean(),
		Params:   []Param{{Name: "q", Value: q.Boolean()}},
		Applied:  []string{"concepts"},
	}
	if len(q.Languages) > 0 {
		translated.Unapplied = append(translated.Unapplied, DimensionLanguages)
		translated.Notes = append(translated.Notes, "fake provider records the requested languages but does not filter by them")
	}
	if q.FromYear != nil || q.ToYear != nil {
		translated.Unapplied = append(translated.Unapplied, DimensionYearRange)
		translated.Notes = append(translated.Notes, "fake provider records the requested year range but does not filter by it")
	}
	if q.OpenAccess {
		translated.Unapplied = append(translated.Unapplied, DimensionOpenAccess)
		translated.Notes = append(translated.Notes, "fake provider records the open-access request but does not filter by it")
	}
	if len(q.Types) > 0 {
		translated.Unapplied = append(translated.Unapplied, DimensionTypes)
		translated.Notes = append(translated.Notes, "fake provider records the requested types but does not filter by them")
	}
	// Relevance is the default ordering, so it is treated as applied (a no-op)
	// rather than reported unapplied; any other requested sort is not applied.
	if sort := strings.ToLower(strings.TrimSpace(q.Sort)); sort != SortDefault && sort != SortRelevance {
		translated.Unapplied = append(translated.Unapplied, DimensionSort)
		translated.Notes = append(translated.Notes, "fake provider records the requested sort order but does not apply it")
	}
	return translated, nil
}

func (f *Fake) Fetch(ctx context.Context, translated TranslatedQuery, cursor Cursor, pageSize int) (Batch, error) {
	if f.Gate != nil {
		select {
		case <-f.Gate:
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
	if f.Err != nil {
		return Batch{}, f.Err
	}
	if pageSize < 1 {
		pageSize = DefaultPageSize
	}
	start := cursor.Offset
	if start < 0 {
		start = 0
	}
	end := start + pageSize
	if end > len(f.Records) {
		end = len(f.Records)
	}
	if start > len(f.Records) {
		start = len(f.Records)
	}
	total := len(f.Records)
	records := make([]Record, 0, end-start)
	for _, record := range f.Records[start:end] {
		if record.Provider == "" {
			record.Provider = f.Key
		}
		if record.ProviderID == "" {
			record.ProviderID = "fake-" + strings.ToLower(TitleKey(record.Title))
		}
		records = append(records, record)
	}
	batch := Batch{Records: records, Total: &total, Warnings: append([]string(nil), f.Warnings...)}
	if end < len(f.Records) {
		batch.HasMore = true
		batch.Next = Cursor{Offset: end}
	}
	return batch, nil
}

func (f *Fake) CitationPage(ctx context.Context, request CitationRequest, cursor Cursor, _ int) (CitationBatch, error) {
	if err := request.Validate(); err != nil {
		return CitationBatch{}, err
	}
	if f.Gate != nil {
		select {
		case <-f.Gate:
		case <-ctx.Done():
			return CitationBatch{}, ctx.Err()
		}
	}
	if f.CitationErr != nil {
		return CitationBatch{}, f.CitationErr
	}
	pages := f.CitationPages[request.Direction]
	index := cursor.Offset
	if index < 0 {
		index = 0
	}
	if index >= len(pages) {
		return CitationBatch{Records: []Record{}, Edges: []CitationEdge{}}, nil
	}
	page := pages[index]
	if page.Provider == "" {
		page.Provider = f.Key
	}
	if page.Direction == "" {
		page.Direction = request.Direction
	}
	if page.Seed.DOI == "" && page.Seed.ProviderID == "" {
		page.Seed = request.Seed
	}
	seed := f.citationSeed(request.Seed)
	records := make([]Record, len(page.Records))
	for i, record := range page.Records {
		if record.Provider == "" {
			record.Provider = f.Key
		}
		if record.ProviderID == "" {
			record.ProviderID = "fake-" + strings.ToLower(TitleKey(record.Title))
		}
		record.Metadata = SanitizeMetadata(record.Metadata)
		records[i] = record
	}
	page.Records = records
	edges := append([]CitationEdge(nil), page.Edges...)
	if len(edges) == 0 {
		for _, record := range records {
			edges = append(edges, CitationEdge{From: seed, To: record.Endpoint()})
		}
	}
	page.Edges = edges
	return page, nil
}

func (f *Fake) citationSeed(id Identifier) CitationEndpoint {
	doi := NormalizeDOI(id.DOI)
	providerID := strings.TrimSpace(id.ProviderID)
	if providerID == "" {
		providerID = doi
	}
	return CitationEndpoint{Provider: f.Key, ProviderID: providerID, DOI: doi}
}

func (f *Fake) Resolve(_ context.Context, id Identifier) (Record, error) {
	doi := NormalizeDOI(id.DOI)
	for _, record := range f.Records {
		if doi != "" && NormalizeDOI(record.DOI) == doi {
			record.Metadata = SanitizeMetadata(record.Metadata)
			return record, nil
		}
		if id.ProviderID != "" && record.ProviderID == id.ProviderID {
			record.Metadata = SanitizeMetadata(record.Metadata)
			return record, nil
		}
	}
	return Record{}, &ProviderError{Provider: f.Key, Code: CodeNotFound, Message: "identifier not found"}
}

var _ CitationProvider = (*Fake)(nil)
