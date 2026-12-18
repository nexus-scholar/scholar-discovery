// Package biorxiv adapts bioRxiv's details API to the discovery provider
// contract. bioRxiv has no search index: it serves date-ordered batches, so
// Translate records the query as local matching state plus the date window
// derived from the year range, and Fetch keeps only preprints whose title or
// abstract match. The adapter is registered opt-in because a window scan is a
// bounded local filter, not an indexed search.
package biorxiv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers/httpx"
)

const Key = "biorxiv"

const (
	// recordsPerPage is fixed by the API: every details call serves 30
	// preprints.
	recordsPerPage = 30
	// pageBudget bounds how many API pages one Fetch may scan while local
	// matching is thinning the window, so a hopeless query cannot walk the
	// whole archive in a single call.
	pageBudget = 30
	// maxRecords is the record budget one Fetch can cover. The engine uses it
	// as this adapter's honest ceiling rather than claiming the archive size.
	maxRecords = pageBudget * recordsPerPage
	// maxScannedOffset is the absolute per-leg scanned-offset ceiling: once
	// a Fetch's cursor reaches it, paging stops at the adapter cap (the
	// arXiv maxQueryResults pattern) instead of returning HasMore forever.
	// The engine re-Fetches as matches trickle in, so the per-Fetch
	// pageBudget alone would let a sparse query scan a whole unbounded
	// window (2013-2100) request by request. 10000 scanned entries is ~11x
	// one Fetch's 900-entry scan budget and ~333 upstream requests worst
	// case per leg, yet generous against this adapter's 900-record cap:
	// matches beyond the first 10000 window entries were never reachable
	// within a bounded local-filter scan anyway.
	maxScannedOffset = 10000
	// dateLayout is the API's interval date format.
	dateLayout = "2006-01-02"
)

const (
	// Local params travel with the stored plan so a replay applies exactly the
	// same post-retrieval filter, but they are never sent to bioRxiv.
	paramFromDate = "local_from_date"
	paramToDate   = "local_to_date"
	paramConcept  = "local_concept"
	paramExclude  = "local_exclude"
)

const (
	// archiveStart is the year bioRxiv began posting preprints. An unbounded
	// from-year clamps here instead of walking empty decades.
	archiveStart = "2013-01-01"
	// archiveEnd keeps an unbounded to-year deterministic: no preprint exists
	// after it, so it is an open upper bound rather than today's date.
	archiveEnd = "2100-12-31"
)

type Config struct {
	Enabled bool
	// BaseURL is the API root. A trailing slash is removed and a cleartext
	// http URL is upgraded to https except for loopback hosts (see
	// httpx.NormalizeBaseURL).
	BaseURL    string
	HTTPClient *http.Client
}

type Provider struct{ config Config }

func New(config Config) *Provider {
	if config.BaseURL == "" {
		config.BaseURL = "https://api.biorxiv.org"
	}
	config.BaseURL = httpx.NormalizeBaseURL(config.BaseURL)
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &Provider{config: config}
}

func (p *Provider) Describe() discovery.Descriptor {
	descriptor := discovery.Descriptor{
		Key: Key, Label: "bioRxiv", Version: "biorxiv-v1",
		Available: p.config.Enabled,
		// The API offers no boolean search, only date batches that this
		// adapter filters locally, so it stays out of the implicit plan.
		OptIn:      true,
		Purposes:   []string{discovery.PurposeHarvest, discovery.PurposeExploratory, discovery.PurposeRecall},
		Credential: discovery.CredentialNotRequired,
		Capabilities: discovery.Capabilities{
			Search: true, BooleanOperators: false, FieldedSearch: false, YearRange: true,
			LanguageFilter: false, OpenAccessFilter: true, CursorPaging: true, ResolveByDOI: true, ResolveByID: true,
			MaxPageSize: maxRecords, MaxRecords: maxRecords,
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
	query, sanitized := query.Sanitized()
	concepts, excludes, dropped := localPlan(query)
	if len(concepts) == 0 {
		return discovery.TranslatedQuery{}, &discovery.Invalid{Field: "query.concepts", Message: "provide at least one positive search term"}
	}
	from, to := dateWindow(query.FromYear, query.ToYear)
	translated := discovery.TranslatedQuery{
		Provider: Key,
		Query:    query.Boolean(),
		Applied:  []string{"local_title_abstract_filter"},
		Unapplied: []string{
			"boolean_operators", "fielded_search",
		},
		Notes: []string{
			"bioRxiv has no search index: the query is matched locally against each preprint's title and abstract (case-insensitive word matching), so concepts AND together, each concept follows its own AND/OR operator, and '-' terms exclude matches",
			"the year range becomes bioRxiv's from/to date window (" + from + " to " + to + "); an unbounded side stays open",
			"no provider total is reported: bioRxiv's messages.total counts every preprint in the date window, not the number of query matches",
			"bioRxiv pages by numeric cursor over the window, so results can shift when new preprints are posted between pages",
		},
	}
	if query.FromYear != nil {
		translated.Applied = append(translated.Applied, discovery.DimensionFromYear)
	}
	if query.ToYear != nil {
		translated.Applied = append(translated.Applied, discovery.DimensionToYear)
	}
	if query.FromYear == nil || query.ToYear == nil {
		translated.Notes = append(translated.Notes, "without both year bounds the window is very large; each Fetch scans a bounded number of pages and reports more results instead of claiming complete coverage")
	}
	if sanitized > 0 {
		translated.Notes = append(translated.Notes, "removed provider syntax punctuation from the executed terms; the approved plan is unchanged")
	}
	if dropped > 0 {
		translated.Notes = append(translated.Notes, fmt.Sprintf("dropped %d term(s) with no searchable words", dropped))
	}
	if len(query.Languages) > 0 {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionLanguages)
		translated.Notes = append(translated.Notes, "bioRxiv cannot filter by language; the requested languages remain plan metadata")
	}
	if query.OpenAccess {
		translated.Applied = append(translated.Applied, discovery.DimensionOpenAccess)
		translated.Notes = append(translated.Notes, "all bioRxiv preprints are open access, so an open-access request needs no filter parameter")
	}
	// Types: every bioRxiv record is a preprint, so only an
	// exactly-{preprint} request is trivially true; any other requested
	// set cannot be expressed and needs no parameter either way.
	if types := normalizedTypes(query.Types); len(types) == 1 && types[0] == discovery.TypePreprint {
		translated.Applied = append(translated.Applied, discovery.DimensionTypes)
		translated.Notes = append(translated.Notes, "every bioRxiv record is a preprint, so the requested types=[preprint] is trivially true and needs no filter parameter")
	} else if len(types) > 0 {
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionTypes)
		translated.Notes = append(translated.Notes, "bioRxiv records are all preprints; the requested types ("+strings.Join(types, ", ")+") cannot be expressed exactly, so no type filter was applied")
	}
	// Sort: the details API scans a date window by cursor and has no sort
	// parameter, so newest and most_cited are unapplied. Relevance sends
	// nothing and is deliberately reported in neither Applied nor
	// Unapplied, matching the other adapters' relevance rule.
	switch strings.ToLower(strings.TrimSpace(query.Sort)) {
	case discovery.SortDefault:
	case discovery.SortRelevance:
		translated.Notes = append(translated.Notes, "bioRxiv has no sort parameter, so a relevance sort is not reported as applied and the date-window scan order is used")
	case discovery.SortNewest, discovery.SortMostCited:
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionSort)
		translated.Notes = append(translated.Notes, "bioRxiv's details API has no sort parameter (it scans a date window by cursor), so the requested "+strings.ToLower(strings.TrimSpace(query.Sort))+" sort was not applied")
	default:
		translated.Unapplied = append(translated.Unapplied, discovery.DimensionSort)
		translated.Notes = append(translated.Notes, "the requested sort preset ("+strings.TrimSpace(query.Sort)+") is not expressible by bioRxiv, so no sort was applied")
	}
	for _, concept := range concepts {
		translated.Params = append(translated.Params, discovery.Param{
			Name: paramConcept, Value: concept.operator + ":" + strings.Join(concept.terms, "|"),
		})
	}
	for _, term := range excludes {
		translated.Params = append(translated.Params, discovery.Param{Name: paramExclude, Value: term})
	}
	translated.Params = append(translated.Params,
		discovery.Param{Name: paramFromDate, Value: from},
		discovery.Param{Name: paramToDate, Value: to},
	)
	return translated, nil
}

// normalizedTypes lowercases and deduplicates the requested type tokens
// without reordering them, so an exactly-{preprint} request is recognised
// even if the caller repeated the token.
func normalizedTypes(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		token := strings.ToLower(strings.TrimSpace(value))
		if token == "" || seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

func (p *Provider) Fetch(ctx context.Context, translated discovery.TranslatedQuery, cursor discovery.Cursor, pageSize int) (discovery.Batch, error) {
	if pageSize < 1 {
		pageSize = discovery.DefaultPageSize
	}
	pageSize = min(pageSize, maxRecords)
	plan, from, to, err := decode(translated)
	if err != nil {
		return discovery.Batch{}, err
	}
	offset := cursor.Offset
	if offset < 0 {
		offset = 0
	}
	batch := discovery.Batch{Records: []discovery.Record{}}
	if from > to {
		batch.Next = discovery.Cursor{Offset: offset}
		batch.Warnings = append(batch.Warnings, "the requested year range ends before bioRxiv's archive begins ("+archiveStart[:4]+"); nothing was scanned")
		return batch, nil
	}
	if offset >= maxScannedOffset {
		batch.Next = discovery.Cursor{Offset: offset}
		batch.Warnings = append(batch.Warnings, scannedOffsetCeilingWarning())
		return batch, nil
	}
	var windowTotal *int
	shortPageWarned := false
	for pages := 0; pages < pageBudget; pages++ {
		envelope, err := p.details(ctx, from, to, offset)
		if err != nil {
			return discovery.Batch{}, err
		}
		total := envelope.total()
		if total != nil {
			windowTotal = total
		}
		collection := envelope.Collection
		if len(collection) == 0 {
			batch.Next = discovery.Cursor{Offset: offset}
			if total != nil && offset < *total {
				// The provider still claims unread records, so the leg must not be
				// recorded as complete coverage.
				batch.HasMore = true
				batch.Warnings = append(batch.Warnings, fmt.Sprintf("bioRxiv returned an empty page at cursor %d although it reported %d preprints in the date window; the scan stopped", offset, *total))
			}
			return batch, nil
		}
		if total != nil && len(collection) < recordsPerPage && offset+len(collection) < *total && !shortPageWarned {
			shortPageWarned = true
			batch.Warnings = append(batch.Warnings, fmt.Sprintf("bioRxiv returned %d records at cursor %d although it reported %d preprints in the date window", len(collection), offset, *total))
		}
		consumed := 0
		for _, entry := range collection {
			consumed++
			record := entry.record()
			if !plan.matches(record) {
				continue
			}
			batch.Records = append(batch.Records, record)
			if len(batch.Records) >= pageSize {
				offset += consumed
				batch.Next = discovery.Cursor{Offset: offset}
				if offset >= maxScannedOffset {
					batch.Warnings = append(batch.Warnings, scannedOffsetCeilingWarning())
					return batch, nil
				}
				batch.HasMore = pagingMore(total, offset, len(collection), consumed)
				if batch.HasMore && total != nil {
					batch.Warnings = append(batch.Warnings, windowTotalWarning(*total))
				}
				return batch, nil
			}
		}
		offset += len(collection)
		if windowExhausted(total, offset, len(collection)) {
			batch.Next = discovery.Cursor{Offset: offset}
			return batch, nil
		}
		if offset >= maxScannedOffset {
			batch.Next = discovery.Cursor{Offset: offset}
			batch.Warnings = append(batch.Warnings, scannedOffsetCeilingWarning())
			return batch, nil
		}
	}
	batch.Next = discovery.Cursor{Offset: offset}
	batch.HasMore = true
	batch.Warnings = append(batch.Warnings, fmt.Sprintf("the local title/abstract filter scanned %d bioRxiv pages without filling the page; paging stopped with more of the date window unread", pageBudget))
	if windowTotal != nil {
		batch.Warnings = append(batch.Warnings, windowTotalWarning(*windowTotal))
	}
	return batch, nil
}

// Resolve answers DOI lookups through the details endpoint. The /na/ version
// segment returns every posted version, so the newest one wins.
func (p *Provider) Resolve(ctx context.Context, id discovery.Identifier) (discovery.Record, error) {
	doi := discovery.NormalizeDOI(id.DOI)
	if doi == "" {
		doi = discovery.NormalizeDOI(normalizeID(id.ProviderID))
	}
	if doi == "" || !strings.Contains(doi, "/") {
		return discovery.Record{}, &discovery.ProviderError{Provider: Key, Code: discovery.CodeBadRequest, Message: "bioRxiv lookups require a DOI"}
	}
	envelope, err := p.get(ctx, p.config.BaseURL+"/details/biorxiv/"+escapeDOI(doi)+"/na/json")
	if err != nil {
		return discovery.Record{}, err
	}
	if len(envelope.Collection) == 0 {
		return discovery.Record{}, &discovery.ProviderError{Provider: Key, Code: discovery.CodeNotFound, Message: "bioRxiv returned no record for the DOI"}
	}
	latest := envelope.Collection[len(envelope.Collection)-1]
	for _, entry := range envelope.Collection {
		if versionNumber(entry.Version) > versionNumber(latest.Version) {
			latest = entry
		}
	}
	return latest.record(), nil
}

func (p *Provider) details(ctx context.Context, from, to string, cursor int) (detailsEnvelope, error) {
	return p.get(ctx, p.config.BaseURL+"/details/biorxiv/"+from+"/"+to+"/"+strconv.Itoa(cursor)+"/json")
}

func (p *Provider) get(ctx context.Context, rawURL string) (detailsEnvelope, error) {
	body, err := httpx.Get(ctx, p.config.HTTPClient, Key, rawURL, nil)
	if err != nil {
		return detailsEnvelope{}, err
	}
	var envelope detailsEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return detailsEnvelope{}, invalidResponse("the bioRxiv response was not a details envelope")
	}
	if len(envelope.Messages) == 0 {
		return detailsEnvelope{}, invalidResponse("the bioRxiv response did not include a messages entry")
	}
	message := envelope.Messages[0]
	if status := strings.ToLower(strings.TrimSpace(message.Status)); status != "ok" {
		return detailsEnvelope{}, statusFailure(message.Status)
	}
	if message.Total.set && message.Total.value < 0 {
		return detailsEnvelope{}, invalidResponse("the bioRxiv response reported a negative window total")
	}
	if message.Count.set && message.Count.value < 0 {
		return detailsEnvelope{}, invalidResponse("the bioRxiv response reported a negative page count")
	}
	return envelope, nil
}

type detailsEnvelope struct {
	Messages   []detailsMessage `json:"messages"`
	Collection []detailsEntry   `json:"collection"`
}

func (e detailsEnvelope) total() *int {
	if len(e.Messages) == 0 || !e.Messages[0].Total.set {
		return nil
	}
	total := e.Messages[0].Total.value
	return &total
}

func scannedOffsetCeilingWarning() string {
	return fmt.Sprintf("bioRxiv scan stopped at the %d-entry scanned-offset ceiling; paging stopped at the adapter cap", maxScannedOffset)
}

func windowTotalWarning(total int) string {
	return fmt.Sprintf("bioRxiv reports %d preprints in the date window; that is the window count, not the number of query matches", total)
}

// pagingMore decides whether another provider page can exist. Without a
// reported total a full page is the only evidence, so it stays conservative.
func pagingMore(total *int, offset, pageRecords, consumed int) bool {
	if total != nil {
		return offset < *total
	}
	return consumed < pageRecords || pageRecords == recordsPerPage
}

func windowExhausted(total *int, offset, pageRecords int) bool {
	if total != nil {
		return offset >= *total
	}
	return pageRecords < recordsPerPage
}

type detailsMessage struct {
	Status   string  `json:"status"`
	Category string  `json:"category"`
	Interval string  `json:"interval"`
	Cursor   flexInt `json:"cursor"`
	Count    flexInt `json:"count"`
	Total    flexInt `json:"total"`
}

// flexInt accepts the API's mixed encoding: some counters arrive as JSON
// numbers and others as numeric strings.
type flexInt struct {
	value int
	set   bool
}

func (f *flexInt) UnmarshalJSON(raw []byte) error {
	text := strings.TrimSpace(string(raw))
	if text == "null" {
		return nil
	}
	if strings.HasPrefix(text, `"`) {
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return err
		}
		text = strings.TrimSpace(decoded)
		if text == "" || strings.EqualFold(text, "NA") {
			return nil
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil {
		return fmt.Errorf("not a whole number: %q", shorten(text, 40))
	}
	f.value, f.set = value, true
	return nil
}

type detailsEntry struct {
	DOI      string `json:"doi"`
	Title    string `json:"title"`
	Authors  string `json:"authors"`
	Date     string `json:"date"`
	Version  string `json:"version"`
	Category string `json:"category"`
	Abstract string `json:"abstract"`
	// Published is the DOI of the published version, or "NA" when the
	// preprint has not been published; License is the upstream licence
	// string. Both are carried only as record metadata (see record).
	Published string `json:"published"`
	License   string `json:"license"`
}

func (e detailsEntry) record() discovery.Record {
	doi := discovery.NormalizeDOI(e.DOI)
	record := discovery.Record{
		Provider: Key, ProviderID: doi, Title: collapse(e.Title),
		DOI: doi, Abstract: collapse(e.Abstract), Authors: []string{},
		Type: "preprint",
	}
	openAccess := true
	record.OpenAccess = &openAccess
	if year := dateYear(e.Date); year != nil {
		record.Year = year
	}
	if category := collapse(e.Category); category != "" {
		record.Venue = "bioRxiv " + category
	} else {
		record.Venue = "bioRxiv"
	}
	for _, author := range strings.Split(e.Authors, ";") {
		if name := collapse(author); name != "" {
			record.Authors = append(record.Authors, name)
		}
	}
	if doi != "" {
		record.URL = "https://www.biorxiv.org/content/" + doi
		if version := strings.TrimSpace(e.Version); version != "" && !strings.EqualFold(version, "NA") {
			record.URL += "v" + version
		}
	}
	if record.ProviderID == "" && discovery.TitleKey(record.Title) != "" {
		record.ProviderID = "biorxiv-" + discovery.TitleKey(record.Title)
	}
	// "NA" is upstream's not-published sentinel (as for Version above), so
	// it is treated as absent rather than normalized into a DOI.
	if published := discovery.NormalizeDOI(e.Published); published != "" && !strings.EqualFold(published, "NA") {
		if record.Metadata == nil {
			record.Metadata = map[string]map[string]string{}
		}
		record.Metadata[Key] = map[string]string{"published_doi": published}
	}
	if license := collapse(e.License); license != "" && !strings.EqualFold(license, "NA") {
		if record.Metadata == nil {
			record.Metadata = map[string]map[string]string{}
		}
		if record.Metadata[Key] == nil {
			record.Metadata[Key] = map[string]string{}
		}
		record.Metadata[Key]["license"] = license
	}
	return record
}

func dateYear(raw string) *int {
	parsed, err := time.Parse(dateLayout, strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	year := parsed.Year()
	return &year
}

func versionNumber(raw string) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	return value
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

func normalizeID(raw string) string {
	id := strings.TrimSpace(raw)
	lower := strings.ToLower(id)
	for _, prefix := range []string{
		"https://www.biorxiv.org/content/", "http://www.biorxiv.org/content/",
		"https://biorxiv.org/content/", "http://biorxiv.org/content/",
		"biorxiv:", "biorxiv ",
	} {
		if strings.HasPrefix(lower, prefix) {
			id = strings.TrimSpace(id[len(prefix):])
			lower = strings.ToLower(id)
			break
		}
	}
	if strings.HasPrefix(lower, "10.") {
		if index := strings.LastIndex(id, "v"); index > 0 {
			suffix := id[index+1:]
			if suffix != "" && isDigits(suffix) {
				id = id[:index]
			}
		}
	}
	return id
}

func isDigits(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return value != ""
}

func statusFailure(status string) *discovery.ProviderError {
	status = collapse(status)
	if status == "" {
		status = "an unknown status"
	}
	failure := &discovery.ProviderError{
		Provider: Key, Code: discovery.CodeBadRequest,
		Message: "bioRxiv rejected the request: " + shorten(status, 160),
	}
	lower := strings.ToLower(status)
	switch {
	case strings.Contains(lower, "rate"), strings.Contains(lower, "limit"), strings.Contains(lower, "too many"):
		failure.Code = discovery.CodeRateLimited
		failure.Message = "bioRxiv rate limited the request: " + shorten(status, 160)
		failure.Retryable = true
	case strings.Contains(lower, "maintenance"), strings.Contains(lower, "unavailable"),
		strings.Contains(lower, "timeout"), strings.Contains(lower, "try again"):
		failure.Code = discovery.CodeTemporary
		failure.Message = "bioRxiv is temporarily unavailable: " + shorten(status, 160)
		failure.Retryable = true
	}
	return failure
}

type localConcept struct {
	operator string
	terms    []string
}

// localPlan splits the normalized query into positive concepts and global
// exclusions. A concept with only negated terms disappears, matching how the
// other adapters guard NOT.
func localPlan(query discovery.Query) ([]localConcept, []string, int) {
	concepts := make([]localConcept, 0, len(query.Concepts))
	excludes := []string{}
	dropped := 0
	for _, concept := range query.Concepts {
		operator := "OR"
		if concept.Operator == "AND" {
			operator = "AND"
		}
		terms := []string{}
		for _, raw := range concept.Terms {
			term := strings.TrimSpace(raw)
			negated := strings.HasPrefix(term, "-")
			if negated {
				term = strings.TrimSpace(strings.TrimPrefix(term, "-"))
			}
			if len(tokenize(term)) == 0 {
				dropped++
				continue
			}
			if negated {
				excludes = append(excludes, term)
				continue
			}
			terms = append(terms, term)
		}
		if len(terms) > 0 {
			concepts = append(concepts, localConcept{operator: operator, terms: terms})
		}
	}
	return concepts, excludes, dropped
}

func dateWindow(from, to *int) (string, string) {
	start, end := archiveStart, archiveEnd
	if from != nil {
		start = fmt.Sprintf("%04d-01-01", *from)
	}
	if to != nil {
		end = fmt.Sprintf("%04d-12-31", *to)
	}
	return start, end
}

type matchConcept struct {
	operator string
	terms    [][]string
}

type matchPlan struct {
	concepts []matchConcept
	excludes [][]string
}

func (m matchPlan) matches(record discovery.Record) bool {
	words := tokenize(record.Title + " " + record.Abstract)
	for _, concept := range m.concepts {
		if concept.operator == "AND" {
			for _, term := range concept.terms {
				if !containsSequence(words, term) {
					return false
				}
			}
			continue
		}
		found := false
		for _, term := range concept.terms {
			if containsSequence(words, term) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, term := range m.excludes {
		if containsSequence(words, term) {
			return false
		}
	}
	return true
}

func tokenize(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func containsSequence(haystack, needle []string) bool {
	if len(needle) == 0 {
		return false
	}
	for start := 0; start+len(needle) <= len(haystack); start++ {
		matched := true
		for index := range needle {
			if haystack[start+index] != needle[index] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func decode(translated discovery.TranslatedQuery) (matchPlan, string, string, error) {
	var plan matchPlan
	from, to := "", ""
	for _, param := range translated.Params {
		switch param.Name {
		case paramFromDate:
			from = strings.TrimSpace(param.Value)
		case paramToDate:
			to = strings.TrimSpace(param.Value)
		case paramConcept:
			operator, terms, ok := strings.Cut(param.Value, ":")
			operator = strings.ToUpper(strings.TrimSpace(operator))
			if !ok || (operator != "AND" && operator != "OR") {
				return matchPlan{}, "", "", invalidResponse("the stored bioRxiv match plan is malformed")
			}
			concept := matchConcept{operator: operator}
			for _, term := range strings.Split(terms, "|") {
				if words := tokenize(term); len(words) > 0 {
					concept.terms = append(concept.terms, words)
				}
			}
			if len(concept.terms) == 0 {
				return matchPlan{}, "", "", invalidResponse("the stored bioRxiv match plan is malformed")
			}
			plan.concepts = append(plan.concepts, concept)
		case paramExclude:
			if words := tokenize(param.Value); len(words) > 0 {
				plan.excludes = append(plan.excludes, words)
			}
		}
	}
	if from == "" || to == "" {
		return matchPlan{}, "", "", invalidResponse("the translated query carried no bioRxiv date window")
	}
	if _, err := time.Parse(dateLayout, from); err != nil {
		return matchPlan{}, "", "", invalidResponse("the translated query carried a malformed bioRxiv date window")
	}
	if _, err := time.Parse(dateLayout, to); err != nil {
		return matchPlan{}, "", "", invalidResponse("the translated query carried a malformed bioRxiv date window")
	}
	if len(plan.concepts) == 0 {
		return matchPlan{}, "", "", invalidResponse("the translated query carried no bioRxiv match terms")
	}
	return plan, from, to, nil
}

// collapse collapses whitespace and strips any remaining C0/DEL/bidi
// controls, so fields built directly for Fetch/Resolve callers are clean
// even without engine acceptance.
func collapse(value string) string {
	cleaned := strings.Join(strings.Fields(value), " ")
	cleaned = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, cleaned)
	return strings.Join(strings.Fields(cleaned), " ")
}

func shorten(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "..."
}

func invalidResponse(message string) error {
	return &discovery.ProviderError{Provider: Key, Code: discovery.CodeInvalidResponse, Message: message}
}

var _ discovery.Provider = (*Provider)(nil)
var _ discovery.Resolver = (*Provider)(nil)
