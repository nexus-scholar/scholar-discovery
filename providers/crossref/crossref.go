// Package crossref adapts the Crossref works API to the discovery provider
// contract. Crossref matches free text approximately, so its translations
// disclose which approved constraints it cannot express.
package crossref

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers/httpx"
)

const Key = "crossref"

var markup = regexp.MustCompile(`<[^>]+>`)

type Config struct {
	Enabled bool
	Mailto  func() string
	// BaseURL is the API root. A trailing slash is removed and a cleartext
	// http URL is upgraded to https except for loopback hosts (see
	// httpx.NormalizeBaseURL).
	BaseURL    string
	HTTPClient *http.Client
}

type Provider struct{ config Config }

func New(config Config) *Provider {
	if config.BaseURL == "" {
		config.BaseURL = "https://api.crossref.org"
	}
	config.BaseURL = httpx.NormalizeBaseURL(config.BaseURL)
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &Provider{config: config}
}

func (p *Provider) Describe() discovery.Descriptor {
	descriptor := discovery.Descriptor{
		Key: Key, Label: "Crossref", Version: "crossref-v1",
		Available:  p.config.Enabled,
		Purposes:   []string{discovery.PurposeHarvest, discovery.PurposeExploratory, discovery.PurposeRecall},
		Credential: discovery.CredentialNotRequired,
		Capabilities: discovery.Capabilities{
			Search: true, BooleanOperators: false, FieldedSearch: false, YearRange: true,
			LanguageFilter: false, OpenAccessFilter: false, CursorPaging: true, ResolveByDOI: true, ResolveByID: false,
			MaxPageSize: 100, MaxRecords: discovery.GlobalCeiling,
		},
	}
	if !descriptor.Available {
		descriptor.DisabledReason = "live provider access is disabled; set NEXUS_DISCOVERY=live"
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
		Provider:  Key,
		Query:     plainText(query),
		Applied:   []string{"free_text"},
		Unapplied: []string{"boolean_operators", "fielded_search"},
		Notes: []string{
			"Crossref receives a free-text approximation; the approved boolean structure is recorded in the plan but not sent verbatim",
		},
	}
	if changed > 0 {
		translated.Notes = append(translated.Notes, "removed provider syntax punctuation from the executed query; the approved plan is unchanged")
	}
	filters := []string{}
	if query.FromYear != nil {
		filters = append(filters, "from-pub-date:"+strconv.Itoa(*query.FromYear)+"-01-01")
		translated.Applied = append(translated.Applied, discovery.DimensionFromYear)
	}
	if query.ToYear != nil {
		filters = append(filters, "until-pub-date:"+strconv.Itoa(*query.ToYear)+"-12-31")
		translated.Applied = append(translated.Applied, discovery.DimensionToYear)
	}
	if tokens := normalizedTokens(query.Types); len(tokens) > 0 {
		mapped, unmapped := mapTypes(tokens)
		if len(unmapped) == 0 {
			// Repeating a filter name ORs its values, so each mapped
			// type gets its own type: entry in the one filter param.
			for _, value := range mapped {
				filters = append(filters, "type:"+value)
			}
			translated.Applied = append(translated.Applied, discovery.DimensionTypes)
		} else {
			translated.Unapplied = append(translated.Unapplied, discovery.DimensionTypes)
			translated.Notes = append(translated.Notes, fmt.Sprintf("Crossref cannot express requested type(s) %s with its type filter; no type filter was sent", strings.Join(unmapped, ", ")))
		}
	}
	if len(query.Languages) > 0 {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionLanguages)
		translated.Notes = append(translated.Notes, "Crossref cannot filter by language; the requested languages remain plan metadata")
	}
	if query.OpenAccess {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionOpenAccess)
		translated.Notes = append(translated.Notes, "Crossref cannot filter for open access; no access claim is made for its records")
	}
	translated.Params = []discovery.Param{{Name: "query", Value: translated.Query}}
	if len(filters) > 0 {
		translated.Params = append(translated.Params, discovery.Param{Name: "filter", Value: strings.Join(filters, ",")})
	}
	// Sort presets that Crossref allows with cursors ride in Params, so
	// Fetch resends them on every cursor page. Date sorts are rejected
	// with cursors (400) and this adapter always cursor-pages, so the
	// newest preset is unapplied rather than sent.
	if field, order, unapplied, note := crossrefSort(query.Sort); field != "" {
		translated.Params = append(translated.Params,
			discovery.Param{Name: "sort", Value: field},
			discovery.Param{Name: "order", Value: order})
		translated.Applied = append(translated.Applied, discovery.DimensionSort)
	} else if unapplied {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionSort)
		translated.Notes = append(translated.Notes, note)
	}
	return translated, nil
}

func (p *Provider) Fetch(ctx context.Context, translated discovery.TranslatedQuery, cursor discovery.Cursor, pageSize int) (discovery.Batch, error) {
	if pageSize < 1 {
		pageSize = discovery.DefaultPageSize
	}
	// Crossref's Aug 2026 cursor rules: every cursor request must resend
	// all original parameters, next-cursor changes per page, and cursors
	// cannot combine with issued/published sorting. Rebuilding from
	// translated.Params (+rows/select/mailto) on every Fetch, reading
	// next-cursor below, and never sending a date sort complies with all
	// three; Translate sends only cursor-compatible sorts (relevance,
	// is-referenced-by-count), which ride in Params and so are resent.
	values := url.Values{}
	for _, param := range translated.Params {
		values.Set(param.Name, param.Value)
	}
	if mailto := p.mailto(); mailto != "" {
		values.Set("mailto", mailto)
	}
	values.Set("rows", strconv.Itoa(pageSize))
	values.Set("select", "DOI,title,author,issued,abstract,container-title,type,URL")
	if cursor.Token == "" {
		values.Set("cursor", "*")
	} else {
		values.Set("cursor", cursor.Token)
	}
	body, err := httpx.Get(ctx, p.config.HTTPClient, Key, p.config.BaseURL+"/works?"+values.Encode(), nil)
	if err != nil {
		return discovery.Batch{}, err
	}
	var envelope worksEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Message.Items == nil {
		return discovery.Batch{}, invalidResponse("the Crossref response was not a works list")
	}
	total := envelope.Message.TotalResults
	batch := discovery.Batch{Records: make([]discovery.Record, 0, len(envelope.Message.Items)), Total: &total}
	if len(envelope.Message.Items) == pageSize && envelope.Message.NextCursor != "" && envelope.Message.NextCursor != cursor.Token {
		batch.HasMore = true
		batch.Next = discovery.Cursor{Token: envelope.Message.NextCursor}
	}
	for _, item := range envelope.Message.Items {
		batch.Records = append(batch.Records, item.record())
	}
	return batch, nil
}

func (p *Provider) Resolve(ctx context.Context, id discovery.Identifier) (discovery.Record, error) {
	doi := discovery.NormalizeDOI(id.DOI)
	if doi == "" {
		return discovery.Record{}, &discovery.ProviderError{Provider: Key, Code: discovery.CodeBadRequest, Message: "Crossref lookups require a DOI"}
	}
	values := url.Values{}
	if mailto := p.mailto(); mailto != "" {
		values.Set("mailto", mailto)
	}
	rawURL := p.config.BaseURL + "/works/" + escapeDOI(doi)
	if encoded := values.Encode(); encoded != "" {
		rawURL += "?" + encoded
	}
	body, err := httpx.Get(ctx, p.config.HTTPClient, Key, rawURL, nil)
	if err != nil {
		return discovery.Record{}, err
	}
	var envelope workEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Message.DOI == "" {
		return discovery.Record{}, invalidResponse("the Crossref response was not a work")
	}
	return envelope.Message.record(), nil
}

type worksEnvelope struct {
	Message struct {
		TotalResults int            `json:"total-results"`
		NextCursor   string         `json:"next-cursor"`
		Items        []crossrefItem `json:"items"`
	} `json:"message"`
}

type workEnvelope struct {
	Message crossrefItem `json:"message"`
}

type crossrefItem struct {
	DOI            string         `json:"DOI"`
	Title          []string       `json:"title"`
	Author         []crossrefName `json:"author"`
	Issued         dateParts      `json:"issued"`
	Abstract       string         `json:"abstract"`
	ContainerTitle []string       `json:"container-title"`
	Type           string         `json:"type"`
	URL            string         `json:"URL"`
}

type crossrefName struct {
	Given  string `json:"given"`
	Family string `json:"family"`
	Name   string `json:"name"`
}

type dateParts struct {
	DateParts [][]int `json:"date-parts"`
}

func (item crossrefItem) record() discovery.Record {
	record := discovery.Record{
		Provider: Key, ProviderID: discovery.NormalizeDOI(item.DOI),
		Title: first(item.Title), DOI: discovery.NormalizeDOI(item.DOI),
		Abstract: plainAbstract(item.Abstract), Venue: first(item.ContainerTitle),
		Type: item.Type, URL: item.URL, Authors: []string{},
	}
	for _, author := range item.Author {
		name := strings.TrimSpace(strings.TrimSpace(author.Given + " " + author.Family))
		if name == "" {
			name = strings.TrimSpace(author.Name)
		}
		if name != "" {
			record.Authors = append(record.Authors, name)
		}
	}
	if len(item.Issued.DateParts) > 0 && len(item.Issued.DateParts[0]) > 0 {
		year := item.Issued.DateParts[0][0]
		record.Year = &year
	}
	if record.URL == "" && record.DOI != "" {
		record.URL = "https://doi.org/" + record.DOI
	}
	if record.ProviderID == "" {
		record.ProviderID = "crossref-" + discovery.TitleKey(record.Title)
	}
	return record
}

func plainText(query discovery.Query) string {
	seen := map[string]bool{}
	terms := []string{}
	for _, concept := range query.Concepts {
		for _, term := range concept.Terms {
			term = strings.TrimSpace(term)
			key := strings.ToLower(term)
			if term != "" && !seen[key] {
				seen[key] = true
				terms = append(terms, term)
			}
		}
	}
	return strings.Join(terms, " ")
}

func plainAbstract(raw string) string {
	text := html.UnescapeString(markup.ReplaceAllString(raw, " "))
	return strings.Join(strings.Fields(text), " ")
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func escapeDOI(doi string) string {
	segments := strings.Split(doi, "/")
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

func (p *Provider) mailto() string {
	if p.config.Mailto == nil {
		return ""
	}
	return strings.TrimSpace(p.config.Mailto())
}

// crossrefTypes maps closed-vocabulary tokens onto Crossref type IDs
// (the /types vocabulary used by the type: filter). preprint has no exact
// mapping: posted-content also covers letters, blogs and posters, and its
// preprint subtype is not filterable. review has none either: Crossref
// has no review type (peer-review is a review of one work, not a survey).
// Tokens outside the closed vocabulary likewise have no mapping, and any
// unmapped token makes the whole dimension unapplied.
var crossrefTypes = map[string]string{
	discovery.TypeArticle: "journal-article", discovery.TypeBook: "book", discovery.TypeDataset: "dataset",
	discovery.TypeDissertation: "dissertation",
}

// mapTypes returns the Crossref type IDs for the requested tokens in
// request order, plus every token with no mapping.
func mapTypes(tokens []string) (mapped, unmapped []string) {
	for _, token := range tokens {
		if value, ok := crossrefTypes[token]; ok {
			mapped = append(mapped, value)
		} else {
			unmapped = append(unmapped, token)
		}
	}
	return mapped, unmapped
}

// crossrefSort resolves a sort preset to Crossref sort/order params. The
// Swagger docs list relevance and is-referenced-by-count as supported
// sorts and name only issued/published/published-print/published-online
// as incompatible with cursors, so those two presets are sent (and
// resent on every cursor page via Params). newest would need a date
// sort, which cursors reject with 400, so it is unapplied. An empty
// preset reports neither applied nor unapplied.
func crossrefSort(preset string) (field, order string, unapplied bool, note string) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case discovery.SortDefault:
		return "", "", false, ""
	case discovery.SortRelevance:
		// Crossref's own sort parameter value, not the query preset.
		return "relevance", "desc", false, ""
	case discovery.SortMostCited:
		return "is-referenced-by-count", "desc", false, ""
	case discovery.SortNewest:
		return "", "", true, "Crossref rejects cursors combined with issued/published sorting (HTTP 400) and this adapter always cursor-pages, so newest-first ordering cannot be sent"
	default:
		return "", "", true, fmt.Sprintf("Crossref has no sort for preset %q; no sort was sent", strings.TrimSpace(preset))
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
