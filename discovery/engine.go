package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Request struct {
	Purpose   string   `json:"purpose,omitempty"`
	Providers []string `json:"providers,omitempty"`
	Query     Query    `json:"query"`
	// Limit caps accepted records per provider leg (subject to provider and
	// engine ceilings).
	Limit int `json:"limit,omitempty"`
	// TotalLimit caps accepted records across the whole run. Zero means no
	// run cap; per-leg limits still apply. It must be between 0 and 1000000.
	TotalLimit int  `json:"total_limit,omitempty"`
	PageSize   int  `json:"page_size,omitempty"`
	Strict     bool `json:"strict,omitempty"`
}

type PlannedLeg struct {
	Provider   string          `json:"provider"`
	Label      string          `json:"label"`
	Skipped    bool            `json:"skipped,omitempty"`
	SkipReason string          `json:"skip_reason,omitempty"`
	Cap        int             `json:"cap"`
	CapSource  string          `json:"cap_source"`
	PageSize   int             `json:"page_size"`
	Translated TranslatedQuery `json:"translated"`
}

type Plan struct {
	Purpose   string       `json:"purpose"`
	Query     Query        `json:"query"`
	QueryText string       `json:"query_text"`
	Legs      []PlannedLeg `json:"legs"`
	Warnings  []string     `json:"warnings"`
	Digest    string       `json:"digest"`
	// TotalLimit is the validated per-run record cap from the request
	// (zero means no run cap). Stored so a persisted plan carries its budget.
	TotalLimit int `json:"total_limit"`
}

type LegResult struct {
	Provider      string          `json:"provider"`
	Status        string          `json:"status"`
	Cap           int             `json:"cap"`
	CapSource     string          `json:"cap_source"`
	PageSize      int             `json:"page_size"`
	Fetched       int             `json:"fetched"`
	ReportedTotal *int            `json:"reported_total,omitempty"`
	Translated    TranslatedQuery `json:"translated"`
	Notes         []string        `json:"notes,omitempty"`
	Error         *ProviderError  `json:"error,omitempty"`
	StartedAt     string          `json:"started_at,omitempty"`
	FinishedAt    string          `json:"finished_at,omitempty"`

	records []Record
}

type Result struct {
	Status         string      `json:"status"`
	Plan           Plan        `json:"plan"`
	Legs           []LegResult `json:"legs"`
	Records        []Record    `json:"records"`
	DuplicateCount int         `json:"duplicate_count"`
	// BudgetExhausted is true when the per-run record cap (Plan.TotalLimit)
	// stopped at least one leg. It is false when a leg merely hit its own
	// per-leg cap, and false when no run cap was set.
	BudgetExhausted bool   `json:"budget_exhausted,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at"`
	FinishedAt      string `json:"finished_at"`
}

type Engine struct {
	Registry      *Registry
	GlobalCeiling int
	Attempts      int
	RetryDelay    func(attempt int) time.Duration
	Concurrency   int
}

// Option configures an Engine at construction. Options are applied in
// order. Numeric options set the corresponding Engine field; the engine's
// existing fallbacks still apply, so a zero or negative value means "use
// the default" and a nil delay selects the default retry backoff.
type Option func(*Engine)

// WithConcurrency bounds how many provider legs run at once.
func WithConcurrency(concurrency int) Option {
	return func(e *Engine) { e.Concurrency = concurrency }
}

// WithAttempts sets how many times a failed page fetch is attempted.
func WithAttempts(attempts int) Option {
	return func(e *Engine) { e.Attempts = attempts }
}

// WithGlobalCeiling caps the records collected per provider leg.
func WithGlobalCeiling(ceiling int) Option {
	return func(e *Engine) { e.GlobalCeiling = ceiling }
}

// WithRetryDelay sets the backoff between fetch attempts.
func WithRetryDelay(delay func(attempt int) time.Duration) Option {
	return func(e *Engine) { e.RetryDelay = delay }
}

func NewEngine(registry *Registry, options ...Option) *Engine {
	engine := &Engine{Registry: registry}
	for _, option := range options {
		if option != nil {
			option(engine)
		}
	}
	return engine
}

func (e *Engine) Providers() []Descriptor {
	if e == nil || e.Registry == nil {
		return []Descriptor{}
	}
	return e.Registry.Descriptors()
}

// Plan validates and translates a request without touching the network.
func (e *Engine) Plan(request Request) (Plan, error) {
	plan := Plan{Purpose: request.Purpose, Warnings: []string{}}
	if request.Purpose != "" && !ValidPurpose(request.Purpose) {
		return plan, invalid("purpose", "use harvest, exploratory or recall")
	}
	query := request.Query.Normalize()
	if err := query.Validate(); err != nil {
		return plan, err
	}
	plan.Query = query
	plan.QueryText = query.Boolean()
	if e == nil || e.Registry == nil || len(e.Registry.Keys()) == 0 {
		return plan, invalid("providers", "no search providers are configured")
	}
	limit := request.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > 1_000_000 {
		return plan, invalid("limit", "must be between 1 and 1000000")
	}
	if request.TotalLimit < 0 || request.TotalLimit > 1_000_000 {
		return plan, invalid("total_limit", "must be between 0 and 1000000")
	}
	plan.TotalLimit = request.TotalLimit
	pageSize := request.PageSize
	if pageSize == 0 {
		pageSize = DefaultPageSize
	}
	if pageSize < 1 {
		return plan, invalid("page_size", "must be positive")
	}
	keys := request.Providers
	if len(keys) == 0 {
		keys = e.Registry.DefaultKeys()
	}
	if len(keys) > MaxProviders {
		return plan, invalid("providers", fmt.Sprintf("use at most %d providers", MaxProviders))
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if key == "" || seen[key] {
			return plan, invalid("providers", "provider keys must be nonempty and unique")
		}
		seen[key] = true
		provider, ok := e.Registry.Provider(key)
		if !ok {
			return plan, invalid("providers", "unknown provider "+key)
		}
		plan.Legs = append(plan.Legs, e.planLeg(provider, key, plan.Purpose, query, limit, pageSize))
	}
	if len(plan.Legs) == 0 {
		return plan, invalid("providers", "provide at least one provider")
	}
	plan.Digest = planDigest(plan)
	if request.Strict {
		if err := strictError(plan); err != nil {
			return plan, err
		}
	}
	return plan, nil
}

// strictDimensions are the requested semantic dimensions whose absence from a
// non-skipped leg's translation refuses a strict plan, in reporting order.
// Structural approximations (for example boolean_operators) are not listed.
// A sort of "relevance" is the default ordering and counts as a no-op, not a
// requested dimension (see dimensionRequested), matching the fake provider.
var strictDimensions = []string{"from_year", "to_year", "year_range", "languages", "open_access", "types", "sort"}

func dimensionRequested(dimension string, query Query) bool {
	switch dimension {
	case "from_year":
		return query.FromYear != nil
	case "to_year":
		return query.ToYear != nil
	case "year_range":
		return query.FromYear != nil || query.ToYear != nil
	case "languages":
		return len(query.Languages) > 0
	case "open_access":
		return query.OpenAccess
	case "types":
		return len(query.Types) > 0
	case "sort":
		return query.Sort != "" && query.Sort != "relevance"
	}
	return false
}

// strictError lists, in leg order, each non-skipped leg that left a requested
// semantic dimension unapplied, with dimensions in strictDimensions order.
func strictError(plan Plan) error {
	offenders := make([]string, 0, len(plan.Legs))
	for _, leg := range plan.Legs {
		if leg.Skipped {
			continue
		}
		dimensions := make([]string, 0, len(strictDimensions))
		for _, dimension := range strictDimensions {
			if contains(leg.Translated.Unapplied, dimension) && dimensionRequested(dimension, plan.Query) {
				dimensions = append(dimensions, dimension)
			}
		}
		if len(dimensions) > 0 {
			offenders = append(offenders, leg.Provider+": "+strings.Join(dimensions, ", "))
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	return invalid("strict", "unapplied requested dimensions: "+strings.Join(offenders, "; "))
}

func (e *Engine) planLeg(provider Provider, key, purpose string, query Query, limit, pageSize int) PlannedLeg {
	descriptor := provider.Describe()
	leg := PlannedLeg{Provider: key, Label: descriptor.Label, CapSource: "request"}
	switch {
	case !descriptor.Available:
		leg.Skipped = true
		leg.SkipReason = descriptor.DisabledReason
		if leg.SkipReason == "" {
			leg.SkipReason = "provider is not available"
		}
	case purpose != "" && !contains(descriptor.Purposes, purpose):
		leg.Skipped = true
		leg.SkipReason = "provider does not support " + purpose + " requests"
	}
	if leg.Skipped {
		return leg
	}
	leg.Cap = limit
	if max := descriptor.Capabilities.MaxRecords; max > 0 && max < leg.Cap {
		leg.Cap, leg.CapSource = max, "provider_ceiling"
	}
	if ceiling := e.ceiling(); ceiling < leg.Cap {
		leg.Cap, leg.CapSource = ceiling, "engine_ceiling"
	}
	leg.PageSize = pageSize
	maxPage := descriptor.Capabilities.MaxPageSize
	if maxPage <= 0 {
		maxPage = MaxPageSize
	}
	if maxPage < leg.PageSize {
		leg.PageSize = maxPage
	}
	translated, err := provider.Translate(query)
	if err != nil {
		leg.Skipped = true
		leg.SkipReason = err.Error()
		return leg
	}
	leg.Translated = translated
	return leg
}

// Resolve performs an optional known-item lookup through one registered
// provider. Adapters without identifier support are refused by capability
// rather than silently returning an empty result.
//
// Gating follows the identifier supplied: a DOI lookup requires
// ResolveByDOI and a provider-ID lookup requires ResolveByID. When both
// identifiers are supplied the adapter's own precedence decides which one
// it acts on (for example arXiv prefers its identifier and PubMed prefers
// the DOI), so the engine admits the call when either supplied identifier
// is supported rather than refusing a lookup the adapter can serve by
// using that identifier and ignoring the other.
func (e *Engine) Resolve(ctx context.Context, providerKey string, id Identifier) (Record, error) {
	if e == nil || e.Registry == nil {
		return Record{}, &ProviderError{Provider: providerKey, Code: CodeBadRequest, Message: "no search providers are configured"}
	}
	provider, ok := e.Registry.Provider(providerKey)
	if !ok {
		return Record{}, &ProviderError{Provider: providerKey, Code: CodeBadRequest, Message: "unknown provider"}
	}
	resolver, ok := provider.(Resolver)
	if !ok {
		return Record{}, &ProviderError{Provider: providerKey, Code: CodeBadRequest, Message: "provider does not support identifier lookups"}
	}
	capabilities := provider.Describe().Capabilities
	hasDOI := NormalizeDOI(id.DOI) != ""
	hasID := strings.TrimSpace(id.ProviderID) != ""
	switch {
	case !hasDOI && !hasID:
		return Record{}, &ProviderError{Provider: providerKey, Code: CodeBadRequest, Message: "provide a DOI or provider identifier"}
	case (hasDOI && capabilities.ResolveByDOI) || (hasID && capabilities.ResolveByID):
	default:
		return Record{}, &ProviderError{Provider: providerKey, Code: CodeBadRequest, Message: "provider does not support identifier lookups"}
	}
	record, err := resolver.Resolve(ctx, id)
	if err != nil {
		return Record{}, AsProviderError(providerKey, err)
	}
	if record.Provider == "" {
		record.Provider = providerKey
	}
	return record, nil
}

// Run executes a plan with one bounded, cancellable leg per provider. Provider
// failures stay on their leg; a run never discards a successful leg's records
// or claims coverage the provider did not report.
func (e *Engine) Run(ctx context.Context, plan Plan) Result {
	return e.RunWithProgress(ctx, plan, nil)
}

// ProgressPage identifies a Progress event carrying the records accepted
// in one acceptance serve. It is the only event the engine emits today;
// run and leg lifecycle outcomes are reported in the final Result, not as
// Progress events.
const ProgressPage = "page"

// Progress reports records accepted from a provider page. Event identifies
// the kind of report (see ProgressPage), Provider identifies the leg, and
// Fetched is the cumulative number of records accepted from that provider
// so far in the run. Records holds only the page just accepted, in page
// order; it has not been duplicate-annotated yet, so Duplicate is false at
// callback time. annotateDuplicates runs only when the run completes, so
// the final Result.Records is authoritative for duplicate flags. Callbacks
// are serialized and run synchronously; they should return promptly. See
// RunWithProgress for ordering and cancellation semantics. The Event field
// is tagged json:"event" while the older fields keep their untagged
// (capitalized) keys, so existing serialized Progress values are unchanged
// apart from the added key; a Progress deserialized from an older payload
// has an empty Event.
type Progress struct {
	Event    string `json:"event"`
	Provider string
	Records  []Record
	Fetched  int
}

// RunWithProgress executes a plan and reports accepted records as pages arrive.
//
// Each acceptance serve that yields at least one accepted record is reported
// once, as Progress{Event: ProgressPage, Provider: <leg>, Records: <records
// accepted in that serve>, Fetched: <cumulative accepted for that provider>}.
// A serve accepts at most the requested page size (or the remaining leg cap
// or run-budget reservation, when smaller). If a provider returns more
// records than requested in one batch, the excess is buffered raw within
// the leg and drained by later serves without refetching, so one provider
// batch yields several page events; the cursor advances only once the
// buffer is empty. No other events are emitted: there are no started,
// finished or cancelled events, so the returned Result is the source for
// lifecycle status.
//
// Callbacks are serialized with a mutex and invoked synchronously on the
// reporting leg, so a callback blocks its leg (backpressure for that
// provider, and for other legs waiting to report) until it returns: keep
// callbacks prompt. Events for one provider preserve page order; across
// providers, interleaving follows completion order under the engine's
// concurrency bound and is not otherwise ordered. Streamed records have
// Duplicate=false at callback time because annotateDuplicates runs only at
// completion; trust the final Result.Records for duplicates.
//
// Cancelling ctx stops a leg at its next page boundary or fetch error (an
// in-flight callback is not interrupted, and a page already fetched may
// still be reported); no further pages are fetched for that leg and the
// returned Result and its legs carry the cancelled status. A nil callback
// behaves exactly like Run.
func (e *Engine) RunWithProgress(ctx context.Context, plan Plan, callback func(Progress)) Result {
	result := Result{Plan: plan, Legs: make([]LegResult, len(plan.Legs)), Records: []Record{}, StartedAt: timestamp()}
	var progressMu sync.Mutex
	report := func(progress Progress) {
		if callback == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		callback(progress)
	}
	for index, leg := range plan.Legs {
		result.Legs[index] = LegResult{
			Provider: leg.Provider, Cap: leg.Cap, CapSource: leg.CapSource, PageSize: leg.PageSize,
			Translated: leg.Translated, Notes: append([]string(nil), leg.Translated.Notes...),
		}
		if leg.Skipped {
			result.Legs[index].Status = LegSkipped
			result.Legs[index].Notes = append(result.Legs[index].Notes, leg.SkipReason)
		}
	}
	concurrency := e.Concurrency
	if concurrency < 1 {
		concurrency = 4
	}
	slots := make(chan struct{}, concurrency)
	var budget *runBudget
	if plan.TotalLimit > 0 {
		budget = &runBudget{remaining: plan.TotalLimit}
	}
	var group sync.WaitGroup
	for index, leg := range plan.Legs {
		if leg.Skipped {
			continue
		}
		provider, ok := e.Registry.Provider(leg.Provider)
		if !ok {
			result.Legs[index].Status = LegSkipped
			result.Legs[index].Notes = append(result.Legs[index].Notes, "provider is no longer registered")
			continue
		}
		group.Add(1)
		go func(index int, leg PlannedLeg, provider Provider) {
			defer group.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			result.Legs[index] = e.runLeg(ctx, provider, leg, report, budget)
		}(index, leg, provider)
	}
	group.Wait()
	for _, leg := range result.Legs {
		result.Records = append(result.Records, leg.records...)
	}
	result.DuplicateCount = annotateDuplicates(result.Records)
	if budget != nil && budget.isExhausted() {
		result.BudgetExhausted = true
	}
	result.Status, result.Error = runStatus(ctx, result.Legs)
	result.FinishedAt = timestamp()
	return result
}

// runBudget is the shared per-run record budget. remaining counts slots not
// yet reserved or committed to an accepted record, so the sum of accepted
// records across legs can never exceed the run cap: a leg reserves slots
// before each acceptance serve (whether the records come from a fresh fetch
// or from the leg's oversized-page buffer) and releases the unused part
// after counting how many records it appended in that serve. Buffered
// records hold no reservation while waiting, so each accepted record is
// covered by exactly one granted reservation and TotalLimit stays exact.
type runBudget struct {
	mu        sync.Mutex
	remaining int
	exhausted bool
}

// reserve takes up to want slots and returns how many were taken (zero when
// the run budget is empty, which also records exhaustion for the result).
func (b *runBudget) reserve(want int) int {
	if want <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remaining <= 0 {
		b.exhausted = true
		return 0
	}
	if want > b.remaining {
		want = b.remaining
	}
	b.remaining -= want
	return want
}

func (b *runBudget) release(unused int) {
	if unused <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.remaining += unused
}

func (b *runBudget) isExhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exhausted
}

func (e *Engine) runLeg(ctx context.Context, provider Provider, leg PlannedLeg, report func(Progress), budget *runBudget) LegResult {
	result := LegResult{
		Provider: leg.Provider, Cap: leg.Cap, CapSource: leg.CapSource, PageSize: leg.PageSize,
		Translated: leg.Translated, Notes: append([]string(nil), leg.Translated.Notes...),
		StartedAt: timestamp(),
	}
	cursor := Cursor{}
	fetched := 0
	seenIDs := map[string]bool{}
	// Request cursors issued in this leg, starting with the initial one:
	// every Next accepted for the following request is added below, so a
	// later Next matching any of them is a paging cycle (A->B->A), not
	// just an immediate repeat.
	seenCursors := map[Cursor]bool{cursor: true}
	zeroAcceptedPages := 0
	pages := 0
	var total *int
	// pending buffers the raw records of one fetched batch that no serve has
	// accepted yet, and batch/batchLen describe that batch. Some providers
	// (Semantic Scholar bulk search) return a whole chunk regardless of the
	// requested page size, so a batch may hold far more records than one
	// serve may accept. Serving from pending without refetching — and
	// advancing cursor only once pending is empty — keeps those records
	// reachable instead of discarding them past the advanced cursor.
	// Acceptance rules (identifier fill, blank-ID and duplicate drops, leg
	// cap) run when a record is served, so buffered records behave exactly
	// like records from a normally sized page. Each serve takes its own
	// budget reservation for the records it may accept and releases the
	// unused part afterwards; buffered records hold no reservation while
	// waiting, so accepted records never exceed granted reservations.
	var pending []Record
	var batch Batch
	batchLen := 0
	// batchAccepted counts records accepted from the current fetched batch
	// across all of its serves; no-progress paging (#26) is judged per
	// fetched batch, once pending drains, not per serve.
	batchAccepted := 0
	for {
		if ctx.Err() != nil {
			result.Status = LegCancelled
			result.Error = AsProviderError(leg.Provider, ctx.Err())
			break
		}
		size := leg.PageSize
		if remaining := leg.Cap - fetched; remaining > 0 && remaining < size {
			size = remaining
		}
		reserve := 0
		if budget != nil {
			want := size
			if legRemaining := leg.Cap - fetched; legRemaining < want {
				want = legRemaining
			}
			reserve = budget.reserve(want)
			if reserve == 0 && want > 0 {
				result.Notes = appendNote(result.Notes, "run record budget exhausted; leg stopped")
				result.Status = LegCapped
				break
			}
			if reserve > 0 {
				size = reserve
			}
		}
		if len(pending) == 0 {
			fetchedBatch, err := e.fetch(ctx, provider, leg.Translated, cursor, size)
			if err != nil {
				if budget != nil {
					budget.release(reserve)
				}
				failure := AsProviderError(leg.Provider, err)
				result.Error = failure
				if ctx.Err() != nil {
					result.Status = LegCancelled
				} else {
					result.Status = LegFailed
				}
				break
			}
			batch = fetchedBatch
			batchLen = len(batch.Records)
			pending = batch.Records
			batchAccepted = 0
			if batch.Total != nil {
				total = batch.Total
			}
			for _, warning := range batch.Warnings {
				result.Notes = appendNote(result.Notes, warning)
			}
		}
		start := len(result.records)
		consumed := 0
		for consumed < len(pending) {
			if fetched >= leg.Cap {
				break
			}
			if size > 0 && len(result.records)-start >= size {
				break
			}
			record := pending[consumed]
			consumed++
			if record.Provider == "" {
				record.Provider = leg.Provider
			}
			if strings.TrimSpace(record.ProviderID) == "" {
				result.Notes = appendNote(result.Notes, "dropped a record without a stable provider identifier")
				continue
			}
			identity := record.Provider + ":" + record.ProviderID
			if seenIDs[identity] {
				result.Notes = appendNote(result.Notes, "dropped a provider record repeated across pages")
				continue
			}
			seenIDs[identity] = true
			record.Metadata = sanitizeMetadata(record.Metadata)
			result.records = append(result.records, record)
			fetched++
		}
		pending = pending[consumed:]
		if budget != nil {
			budget.release(reserve - (len(result.records) - start))
		}
		if len(result.records) > start {
			report(Progress{Event: ProgressPage, Provider: leg.Provider, Records: append([]Record(nil), result.records[start:]...), Fetched: fetched})
		}
		batchAccepted += len(result.records) - start
		if len(pending) > 0 {
			// Records from this batch remain buffered; serve them next
			// without advancing the cursor or fetching again. Reaching the
			// leg cap leaves the rest unaccepted and ends the leg capped.
			// No-progress accounting waits until the batch has drained:
			// intermediate serves that accept nothing are not yet a
			// zero-progress page.
			if fetched >= leg.Cap {
				result.Status = LegCapped
				break
			}
			continue
		}
		if batchAccepted > 0 {
			zeroAcceptedPages = 0
		} else {
			zeroAcceptedPages++
		}
		pages++
		if !batch.HasMore {
			result.Status = LegComplete
			break
		}
		if batchLen == 0 {
			// A provider that claims more pages but delivered nothing must not
			// be recorded as complete coverage.
			result.Notes = appendNote(result.Notes, "provider returned no records while reporting more pages; the leg ended capped rather than complete")
			result.Status = LegCapped
			break
		}
		if batch.Next == cursor {
			result.Notes = appendNote(result.Notes, "provider returned a repeated page cursor; paging stopped before coverage was exhausted")
			result.Status = LegCapped
			break
		}
		if seenCursors[batch.Next] {
			result.Notes = appendNote(result.Notes, "provider returned a cursor already seen in this leg; paging stopped before coverage was exhausted")
			result.Status = LegCapped
			break
		}
		if zeroAcceptedPages >= maxConsecutiveZeroAcceptedPages {
			result.Notes = appendNote(result.Notes, fmt.Sprintf("provider made no accepted progress for %d consecutive pages; paging stopped before coverage was exhausted", zeroAcceptedPages))
			result.Status = LegCapped
			break
		}
		seenCursors[batch.Next] = true
		cursor = batch.Next
		if fetched >= leg.Cap {
			result.Status = LegCapped
			break
		}
		if pages > maxPagesPerLeg(leg.Cap) {
			result.Notes = appendNote(result.Notes, "provider leg reached the maximum pages for its cap; paging stopped before coverage was exhausted")
			result.Status = LegCapped
			break
		}
	}
	result.Fetched = fetched
	result.ReportedTotal = total
	result.FinishedAt = timestamp()
	return result
}

// maxConsecutiveZeroAcceptedPages bounds a leg's consecutive pages that
// accept nothing new (every record dropped as identifier-less or repeated,
// or a replay under fresh cursors). Two such pages are tolerated for
// sparse legitimate paging; the third stops the leg capped instead of
// hammering the provider until caller cancellation.
const maxConsecutiveZeroAcceptedPages = 3

// maxPagesPerLeg is the absolute per-leg page bound derived from the leg
// cap. With the zero-progress rule above, a leg that has not stopped can
// spend at most two zero-accepted pages before each accepted page, and
// needs at most cap accepted pages (one accepted record each, the worst
// legitimate case) to reach its cap: 3*cap pages. The threshold slack
// keeps the bound from firing on the page that legitimately reaches the
// cap or completes, so it is defense in depth against a cursor or
// accounting bug rather than a limit legitimate paging can hit --
// including sparse-filter adapters whose single Fetch scans many upstream
// pages and may legitimately yield only one accepted record per engine
// fetch: those need at most cap fetches, never more.
func maxPagesPerLeg(legCap int) int {
	if legCap < 1 {
		legCap = 1
	}
	const maxInt = int(^uint(0) >> 1)
	if legCap > (maxInt-maxConsecutiveZeroAcceptedPages)/3 {
		return maxInt
	}
	return 3*legCap + maxConsecutiveZeroAcceptedPages
}

// maxRetryWait bounds a single wait between fetch attempts. A provider
// Retry-After hint (or a custom RetryDelay) that asks for more is capped at
// this value so an absurd header cannot stall a run; cancellation still
// interrupts the wait immediately. The number of attempts stays bounded by
// Engine.Attempts regardless.
const maxRetryWait = 30 * time.Second

func (e *Engine) fetch(ctx context.Context, provider Provider, translated TranslatedQuery, cursor Cursor, pageSize int) (Batch, error) {
	attempts := e.Attempts
	if attempts < 1 {
		attempts = 2
	}
	for attempt := 1; ; attempt++ {
		batch, err := provider.Fetch(ctx, translated, cursor, pageSize)
		if err == nil {
			return batch, nil
		}
		failure := AsProviderError(translated.Provider, err)
		if !failure.Retryable || attempt >= attempts || ctx.Err() != nil {
			return Batch{}, failure
		}
		delay := e.retryWait(attempt, failure.RetryAfter)
		if delay <= 0 {
			continue
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
}

func (e *Engine) delay(attempt int) time.Duration {
	if e.RetryDelay != nil {
		return e.RetryDelay(attempt)
	}
	return time.Duration(attempt) * 250 * time.Millisecond
}

// retryWait is the wait before the next attempt: the larger of the engine's
// own backoff for this attempt and the provider's Retry-After hint, floored
// at zero and capped at maxRetryWait. Waiting stays cancellation-aware in
// fetch, which selects on ctx.Done while sleeping.
func (e *Engine) retryWait(attempt int, hint time.Duration) time.Duration {
	wait := e.delay(attempt)
	if hint > wait {
		wait = hint
	}
	if wait < 0 {
		return 0
	}
	if wait > maxRetryWait {
		return maxRetryWait
	}
	return wait
}

func (e *Engine) ceiling() int {
	if e.GlobalCeiling > 0 {
		return e.GlobalCeiling
	}
	return GlobalCeiling
}

func runStatus(ctx context.Context, legs []LegResult) (string, string) {
	ran, failed, incomplete := 0, 0, 0
	failureCode := ""
	for _, leg := range legs {
		switch leg.Status {
		case LegSkipped:
			incomplete++
			continue
		}
		ran++
		switch leg.Status {
		case LegFailed:
			failed++
			if leg.Error != nil && failureCode == "" {
				failureCode = leg.Error.Code
			}
		case LegCancelled:
			return RunCancelled, ""
		case LegCapped:
			incomplete++
		}
	}
	switch {
	case ran == 0:
		return RunFailed, "no configured provider could run this request"
	case failed == ran:
		if failureCode != "" {
			return RunFailed, "all provider legs failed: " + failureCode
		}
		return RunFailed, "all provider legs failed"
	case ctx.Err() != nil:
		return RunCancelled, ""
	case failed > 0 || incomplete > 0:
		return RunPartial, ""
	default:
		return RunSucceeded, ""
	}
}

func annotateDuplicates(records []Record) int {
	first := map[string]int{}
	count := 0
	for index := range records {
		key := records[index].Key()
		if key == "" {
			continue
		}
		if previous, seen := first[key]; seen {
			records[index].Duplicate = true
			records[index].DuplicateOf = records[previous].Provider + ":" + records[previous].ProviderID
			count++
			continue
		}
		first[key] = index
	}
	return count
}

// ComputedDigest recomputes the plan digest from its content so a persisted
// plan can be checked for tampering rather than trusted by its stored label.
func (p Plan) ComputedDigest() string {
	p.Digest = ""
	return planDigest(p)
}

func planDigest(plan Plan) string {
	raw, err := json.Marshal(struct {
		Purpose    string       `json:"purpose"`
		Query      Query        `json:"query"`
		QueryText  string       `json:"query_text"`
		Legs       []PlannedLeg `json:"legs"`
		TotalLimit int          `json:"total_limit"`
	}{plan.Purpose, plan.Query, plan.QueryText, plan.Legs, plan.TotalLimit})
	if err != nil {
		return ""
	}
	return digest(raw)
}

func appendNote(notes []string, note string) []string {
	note = strings.TrimSpace(note)
	if note == "" {
		return notes
	}
	for _, existing := range notes {
		if existing == note {
			return notes
		}
	}
	return append(notes, note)
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// Bounds for Record.Metadata enforced by sanitizeMetadata on acceptance.
// A record normally carries metadata from its own provider only, so four
// providers already allows corroborating sources without letting one
// record bloat a whole run; eight fields per provider is generous for
// auxiliary values (bioRxiv uses two); and 200 runes per value comfortably
// covers DOIs and licence names while keeping metadata from becoming a
// second, unbounded abstract channel. Excess is dropped deterministically
// (sorted keys) rather than failing the leg.
const (
	maxMetadataProviders       = 4
	maxMetadataKeysPerProvider = 8
	maxMetadataValueRunes      = 200
)

type trimmedKey struct{ key, raw string }

// metadataKeys returns the map keys trimmed, empties dropped, sorted by
// trimmed key (raw key breaks ties between keys that trim to the same
// string) so excess dropping in sanitizeMetadata is deterministic.
func metadataKeys[V any](values map[string]V) []trimmedKey {
	keys := make([]trimmedKey, 0, len(values))
	for raw := range values {
		if key := strings.TrimSpace(raw); key != "" {
			keys = append(keys, trimmedKey{key: key, raw: raw})
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].key != keys[j].key {
			return keys[i].key < keys[j].key
		}
		return keys[i].raw < keys[j].raw
	})
	return keys
}

// sanitizeMetadata builds a NEW bounded copy of adapter-supplied metadata:
// keys are trimmed (empties dropped, duplicates after trimming resolved
// deterministically), values have whitespace collapsed to single spaces
// (empties dropped) and are truncated to maxMetadataValueRunes. Providers
// or fields that contribute nothing do not consume the bounds, and no leg
// note is added: sanitizing never fails. An empty result is nil so the
// omitempty JSON field disappears.
func sanitizeMetadata(metadata map[string]map[string]string) map[string]map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	cleaned := make(map[string]map[string]string, min(len(metadata), maxMetadataProviders))
	for _, provider := range metadataKeys(metadata) {
		if len(cleaned) >= maxMetadataProviders {
			break
		}
		if _, seen := cleaned[provider.key]; seen {
			continue
		}
		inner := make(map[string]string, min(len(metadata[provider.raw]), maxMetadataKeysPerProvider))
		for _, field := range metadataKeys(metadata[provider.raw]) {
			if len(inner) >= maxMetadataKeysPerProvider {
				break
			}
			if _, seen := inner[field.key]; seen {
				continue
			}
			value := strings.Join(strings.Fields(metadata[provider.raw][field.raw]), " ")
			if value == "" {
				continue
			}
			if utf8.RuneCountInString(value) > maxMetadataValueRunes {
				value = strings.TrimSpace(string([]rune(value)[:maxMetadataValueRunes]))
				if value == "" {
					continue
				}
			}
			inner[field.key] = value
		}
		if len(inner) > 0 {
			cleaned[provider.key] = inner
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func timestamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
