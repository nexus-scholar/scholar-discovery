// Package openalex adapts the OpenAlex works API to the discovery provider
// contract. It uses cursor paging, scopes boolean text to title and abstract,
// and never sends contact details.
package openalex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers/httpx"
)

const Key = "openalex"

// worksSelect is the bounded projection sent on every OpenAlex works list
// request (Fetch and both citation pages). It lists every top-level field
// declared on openAlexWork: record() consumes all of them except
// ReferencedWorks, which citation chasing reads from the resolved seed. The
// envelope's meta count/next_cursor are unaffected by select. The single-work
// resolveWork fetch stays unprojected: it returns one record and uses its own
// request building.
const worksSelect = "id,doi,title,display_name,publication_year,authorships,abstract_inverted_index,primary_location,best_oa_location,type,open_access,referenced_works"

type Config struct {
	Enabled bool
	APIKey  func() string
	// BaseURL is the API root. A trailing slash is removed and a cleartext
	// http URL is upgraded to https except for loopback hosts (see
	// httpx.NormalizeBaseURL).
	BaseURL    string
	HTTPClient *http.Client
}

type Provider struct{ config Config }

func New(config Config) *Provider {
	if config.BaseURL == "" {
		config.BaseURL = "https://api.openalex.org"
	}
	config.BaseURL = httpx.NormalizeBaseURL(config.BaseURL)
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &Provider{config: config}
}

func (p *Provider) Describe() discovery.Descriptor {
	descriptor := discovery.Descriptor{
		Key: Key, Label: "OpenAlex", Version: "openalex-v1",
		Available:  p.config.Enabled,
		Purposes:   []string{discovery.PurposeHarvest, discovery.PurposeExploratory, discovery.PurposeRecall},
		Credential: discovery.CredentialKeylessSharedBudget,
		Capabilities: discovery.Capabilities{
			Search: true, BooleanOperators: true, FieldedSearch: true, YearRange: true,
			LanguageFilter: true, OpenAccessFilter: true, CursorPaging: true, ResolveByDOI: true, ResolveByID: true,
			References: true, Citations: true,
			MaxPageSize: 100, MaxRecords: discovery.GlobalCeiling,
		},
	}
	if !descriptor.Available {
		descriptor.DisabledReason = "live provider access is disabled; set NEXUS_DISCOVERY=live"
	}
	if p.key() != "" {
		descriptor.Credential = discovery.CredentialPresent
	}
	return descriptor
}

func (p *Provider) Translate(query discovery.Query) (discovery.TranslatedQuery, error) {
	if err := query.Validate(); err != nil {
		return discovery.TranslatedQuery{}, err
	}
	query = query.Normalize()
	query, changed := query.Sanitized()
	translated := discovery.TranslatedQuery{
		Provider: Key,
		Query:    query.Boolean(),
		Applied:  []string{"title_and_abstract_search"},
		Notes: []string{
			"OpenAlex applies word and phrase matching inside title and abstract; the approved boolean expression is sent verbatim and its grouping is not independently verified",
		},
	}
	if changed > 0 {
		translated.Notes = append(translated.Notes, "removed provider syntax punctuation from the executed query; the approved plan is unchanged")
	}
	filters := []string{"title_and_abstract.search:" + query.Boolean()}
	if query.FromYear != nil {
		filters = append(filters, "from_publication_date:"+strconv.Itoa(*query.FromYear)+"-01-01")
		translated.Applied = append(translated.Applied, discovery.DimensionFromYear)
	}
	if query.ToYear != nil {
		filters = append(filters, "to_publication_date:"+strconv.Itoa(*query.ToYear)+"-12-31")
		translated.Applied = append(translated.Applied, discovery.DimensionToYear)
	}
	if len(query.Languages) > 0 {
		filters = append(filters, "language:"+strings.Join(query.Languages, "|"))
		translated.Applied = append(translated.Applied, discovery.DimensionLanguages)
	}
	if query.OpenAccess {
		filters = append(filters, "is_oa:true")
		translated.Applied = append(translated.Applied, discovery.DimensionOpenAccess)
	}
	if tokens := normalizedTokens(query.Types); len(tokens) > 0 {
		mapped, unmapped := mapTypes(tokens)
		if len(unmapped) == 0 {
			filters = append(filters, "type:"+strings.Join(mapped, "|"))
			translated.Applied = append(translated.Applied, discovery.DimensionTypes)
		} else {
			translated.Unapplied = append(translated.Unapplied, discovery.DimensionTypes)
			translated.Notes = append(translated.Notes, fmt.Sprintf("OpenAlex has no matching work type for %s; no type filter was sent", strings.Join(unmapped, ", ")))
		}
	}
	// OpenAlex sorts with "<field>:desc"; a leading minus is rejected (400).
	// relevance is sent explicitly (relevance_score:desc, which needs an
	// active search filter — always present above) rather than relying on
	// the provider default, so Applied always means a sort was sent.
	sortParam, sortUnapplied, sortNote := openAlexSort(query.Sort)
	translated.Params = []discovery.Param{{Name: "filter", Value: strings.Join(filters, ",")}}
	if sortParam != "" {
		translated.Params = append(translated.Params, discovery.Param{Name: "sort", Value: sortParam})
		translated.Applied = append(translated.Applied, discovery.DimensionSort)
	}
	if sortUnapplied {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionSort)
		translated.Notes = append(translated.Notes, sortNote)
	}
	sort.Strings(translated.Applied)
	return translated, nil
}

func (p *Provider) Fetch(ctx context.Context, translated discovery.TranslatedQuery, cursor discovery.Cursor, pageSize int) (discovery.Batch, error) {
	if pageSize < 1 {
		pageSize = discovery.DefaultPageSize
	}
	values := url.Values{}
	for _, param := range translated.Params {
		values.Set(param.Name, param.Value)
	}
	values.Set("per-page", strconv.Itoa(pageSize))
	values.Set("cursor", openAlexCursor(cursor.Token))
	values.Set("select", worksSelect)
	if key := p.key(); key != "" {
		values.Set("api_key", key)
	}
	body, err := httpx.Get(ctx, p.config.HTTPClient, Key, p.config.BaseURL+"/works?"+values.Encode(), nil)
	if err != nil {
		return discovery.Batch{}, err
	}
	var envelope worksEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Results == nil {
		return discovery.Batch{}, invalidResponse("the OpenAlex response was not a works list")
	}
	batch := discovery.Batch{Records: make([]discovery.Record, 0, len(envelope.Results))}
	if envelope.Meta.NextCursor != "" {
		batch.HasMore = true
		batch.Next = discovery.Cursor{Token: envelope.Meta.NextCursor}
	}
	if envelope.Meta.Count != nil {
		total := *envelope.Meta.Count
		batch.Total = &total
	}
	for _, work := range envelope.Results {
		batch.Records = append(batch.Records, work.record())
	}
	return batch, nil
}

func (p *Provider) Resolve(ctx context.Context, id discovery.Identifier) (discovery.Record, error) {
	work, err := p.resolveWork(ctx, id)
	if err != nil {
		return discovery.Record{}, err
	}
	return work.record(), nil
}

// resolveWork performs the identifier lookup shared by Resolve and citation
// chasing, which needs the referenced works that a Record does not carry.
func (p *Provider) resolveWork(ctx context.Context, id discovery.Identifier) (openAlexWork, error) {
	doi := discovery.NormalizeDOI(id.DOI)
	path := ""
	switch {
	case doi != "":
		path = "https://doi.org/" + escapeSegments(doi)
	case id.ProviderID != "":
		// A lone "." or ".." identifier must not become a dot segment in
		// the request path; PathEscape leaves both untouched.
		switch id.ProviderID {
		case ".":
			path = "%2E"
		case "..":
			path = "%2E%2E"
		default:
			path = url.PathEscape(id.ProviderID)
		}
	default:
		return openAlexWork{}, &discovery.ProviderError{Provider: Key, Code: discovery.CodeBadRequest, Message: "provide a DOI or OpenAlex identifier"}
	}
	values := url.Values{}
	if key := p.key(); key != "" {
		values.Set("api_key", key)
	}
	rawURL := p.config.BaseURL + "/works/" + path
	if encoded := values.Encode(); encoded != "" {
		rawURL += "?" + encoded
	}
	body, err := httpx.Get(ctx, p.config.HTTPClient, Key, rawURL, nil)
	if err != nil {
		return openAlexWork{}, err
	}
	var work openAlexWork
	if err := json.Unmarshal(body, &work); err != nil || work.ID == "" {
		return openAlexWork{}, invalidResponse("the OpenAlex response was not a work")
	}
	return work, nil
}

type worksEnvelope struct {
	Meta struct {
		Count      *int   `json:"count"`
		NextCursor string `json:"next_cursor"`
	} `json:"meta"`
	Results []openAlexWork `json:"results"`
}

type openAlexWork struct {
	ID                    string           `json:"id"`
	DOI                   string           `json:"doi"`
	Title                 string           `json:"title"`
	DisplayName           string           `json:"display_name"`
	PublicationYear       *int             `json:"publication_year"`
	Authorships           []authorship     `json:"authorships"`
	AbstractInvertedIndex map[string][]int `json:"abstract_inverted_index"`
	PrimaryLocation       *location        `json:"primary_location"`
	BestOALocation        *location        `json:"best_oa_location"`
	Type                  string           `json:"type"`
	ReferencedWorks       []string         `json:"referenced_works"`
	OpenAccess            *struct {
		IsOA bool `json:"is_oa"`
	} `json:"open_access"`
}

type authorship struct {
	Author struct {
		DisplayName string `json:"display_name"`
	} `json:"author"`
}

type location struct {
	LandingPageURL string `json:"landing_page_url"`
	PDFURL         string `json:"pdf_url"`
	Source         *struct {
		DisplayName string `json:"display_name"`
	} `json:"source"`
}

func (w openAlexWork) record() discovery.Record {
	record := discovery.Record{
		Provider: Key, ProviderID: openAlexID(w.ID), Title: firstNonEmpty(w.Title, w.DisplayName),
		DOI: discovery.NormalizeDOI(w.DOI), Year: w.PublicationYear, Authors: []string{},
		Abstract: rebuildAbstract(w.AbstractInvertedIndex), Type: w.Type,
	}
	for _, authorship := range w.Authorships {
		if name := strings.TrimSpace(authorship.Author.DisplayName); name != "" {
			record.Authors = append(record.Authors, name)
		}
	}
	if w.PrimaryLocation != nil {
		if w.PrimaryLocation.Source != nil {
			record.Venue = w.PrimaryLocation.Source.DisplayName
		}
		record.URL = w.PrimaryLocation.LandingPageURL
	}
	if w.BestOALocation != nil {
		if record.URL == "" {
			record.URL = w.BestOALocation.LandingPageURL
		}
		if record.URL == "" {
			record.URL = w.BestOALocation.PDFURL
		}
	}
	if record.URL == "" && record.DOI != "" {
		record.URL = "https://doi.org/" + record.DOI
	}
	if w.OpenAccess != nil {
		isOA := w.OpenAccess.IsOA
		record.OpenAccess = &isOA
	}
	if record.ProviderID == "" {
		record.ProviderID = record.DOI
	}
	return record
}

func openAlexID(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "https://openalex.org/")
}

func (p *Provider) key() string {
	if p.config.APIKey == nil {
		return ""
	}
	return strings.TrimSpace(p.config.APIKey())
}

func escapeSegments(value string) string {
	segments := strings.Split(value, "/")
	for index, segment := range segments {
		// PathEscape leaves "." and ".." intact, which would let a
		// crafted DOI walk the request path to a different endpoint on
		// the same host; encode the raw dot segments explicitly.
		switch segment {
		case ".":
			segments[index] = "%2E"
		case "..":
			segments[index] = "%2E%2E"
		default:
			segments[index] = url.PathEscape(segment)
		}
	}
	return strings.Join(segments, "/")
}

// maxAbstractWordSpan bounds the highest word position accepted from a
// tiny abstract_inverted_index. Scholarly abstracts run to a few hundred
// words; 10,000 is generous headroom for unusually long abstracts while
// keeping the accepted span for a small index trivially bounded. Larger
// spans are accepted only when the index supplies proportionally many
// positions (see rebuildAbstract), so acceptance is never driven by a
// claimed position alone.
const maxAbstractWordSpan = 10_000

// Bounds on the rebuild itself (issue #40): the joined output is estimated
// before allocating it, so one long word repeated at many positions cannot
// amplify a small payload into a huge Join. Legitimate abstracts are a few
// hundred words and a few KB; 1 MiB of joined output and 250k positions are
// generous headroom that still drops pathological indexes to "".
const (
	maxAbstractPositions = 250_000
	maxAbstractJoinBytes = 1 << 20
)

// rebuildAbstract reconstructs an abstract from an OpenAlex inverted
// index without ever allocating in proportion to a claimed position:
// positions are held sparsely (position -> word) and joined in order.
//
// The index is provider-controlled, so a span is accepted only if it is
// plausible for the entries actually supplied: the highest position must
// be <= max(maxAbstractWordSpan, 4*totalPositions), where totalPositions
// counts every non-negative entry. A larger span is pathological (e.g. a
// single entry claiming position 10^9) and the abstract is dropped ("")
// rather than rebuilt partial or garbled. Negative positions are ignored.
// If several words claim the same position, whichever the map iteration
// assigns last wins, as before.
func rebuildAbstract(index map[string][]int) string {
	highest := -1
	total := 0
	for _, positions := range index {
		for _, position := range positions {
			if position < 0 {
				continue
			}
			total++
			if position > highest {
				highest = position
			}
		}
	}
	if total == 0 || total > maxAbstractPositions {
		return ""
	}
	// Reject highest > max(maxAbstractWordSpan, 4*total). The 4*total
	// comparison is written by division so a MaxInt highest cannot
	// overflow a multiplication.
	if highest > maxAbstractWordSpan &&
		(highest/4 > total || (highest/4 == total && highest%4 != 0)) {
		return ""
	}
	byPosition := make(map[int]string)
	for word, positions := range index {
		for _, position := range positions {
			if position >= 0 {
				byPosition[position] = word
			}
		}
	}
	ordered := make([]int, 0, len(byPosition))
	for position := range byPosition {
		ordered = append(ordered, position)
	}
	sort.Ints(ordered)
	words := make([]string, len(ordered))
	joinedBytes := 0
	for i, position := range ordered {
		word := byPosition[position]
		// Estimate the Join output before allocating it: a single long
		// word repeated at many positions must not amplify into an
		// unbounded allocation. Spaces add at most one byte per word.
		if joinedBytes > maxAbstractJoinBytes-len(word) {
			return ""
		}
		joinedBytes += len(word) + 1
		words[i] = word
	}
	return strings.Join(words, " ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// openAlexWorkTypes is the closed discovery vocabulary mapped onto
// OpenAlex work types, which carry the same six values (see the OpenAlex
// work-types vocabulary). Tokens outside the closed vocabulary have no
// mapping and make the whole dimension unapplied.
var openAlexWorkTypes = map[string]string{
	discovery.TypeArticle: "article", discovery.TypeBook: "book", discovery.TypeDataset: "dataset",
	discovery.TypeDissertation: "dissertation", discovery.TypePreprint: "preprint", discovery.TypeReview: "review",
}

// mapTypes returns the OpenAlex type values for the requested tokens in
// request order, plus every token with no mapping.
func mapTypes(tokens []string) (mapped, unmapped []string) {
	for _, token := range tokens {
		if value, ok := openAlexWorkTypes[token]; ok {
			mapped = append(mapped, value)
		} else {
			unmapped = append(unmapped, token)
		}
	}
	return mapped, unmapped
}

// openAlexSort resolves a sort preset to its OpenAlex sort value. An empty
// preset sends nothing and reports neither applied nor unapplied; an
// unknown preset is unapplied with an explanatory note.
func openAlexSort(preset string) (value string, unapplied bool, note string) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case discovery.SortDefault:
		return "", false, ""
	case discovery.SortRelevance:
		return "relevance_score:desc", false, ""
	case discovery.SortNewest:
		return "publication_date:desc", false, ""
	case discovery.SortMostCited:
		return "cited_by_count:desc", false, ""
	default:
		return "", true, fmt.Sprintf("OpenAlex has no sort for preset %q; no sort was sent", strings.TrimSpace(preset))
	}
}

// normalizedTokens lowercases and deduplicates tokens without reordering.
func normalizedTokens(tokens []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, token := range tokens {
		token = strings.ToLower(strings.TrimSpace(token))
		if token != "" && !seen[token] {
			seen[token] = true
			out = append(out, token)
		}
	}
	return out
}

func invalidResponse(message string) error {
	return &discovery.ProviderError{Provider: Key, Code: discovery.CodeInvalidResponse, Message: message}
}

var _ discovery.Provider = (*Provider)(nil)
var _ discovery.Resolver = (*Provider)(nil)
