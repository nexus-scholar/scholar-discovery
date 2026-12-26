package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

// Plan is the persisted, replayable form of a Request. JSON null-vs-empty:
// Plan() always emits non-null Legs/Warnings slices, but a hand-built or
// error-returned Plan may carry nulls — consumers must treat null as empty
// for Legs, Warnings, Translated.Params/Applied, and Record.Authors.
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
	// SchemaVersion versions the persisted plan shape. Plan stamps it 1;
	// versions above 1 are refused at Run entry (legs skipped, no fetch).
	// A legacy persisted plan written before this field existed decodes
	// with 0 (the absent field), still unmarshals and still runs (Run
	// revalidates regardless of digest), but see ComputedDigest: a
	// legacy plan's stored pre-freeze digest is unverifiable against
	// the freeze digest, because 0 is now serialized into the digest
	// input where pre-freeze digests had no such field. Result carries
	// the plan (Result.Plan), so a serialized Result records the same
	// schema version for the plan it executed.
	SchemaVersion int `json:"schema_version"`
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
	// BudgetExhausted is true only when the run actually consumed the whole
	// per-run record cap (Plan.TotalLimit > 0 and the committed accepted
	// count reached TotalLimit at run end) AND at least one leg stopped
	// because it still wanted more records than the spent budget allowed.
	// It is false when no run cap was set, when a leg merely hit its own
	// per-leg cap, and when the records happened to end exactly at the cap
	// with every leg completing naturally (no leg wanted another page).
	BudgetExhausted bool   `json:"budget_exhausted,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at"`
	FinishedAt      string `json:"finished_at"`
}

// Engine executes plans against a Registry. Configure its fields at
// construction (see NewEngine options) or before first use, and do not
// mutate them while Plan or Run calls are in flight: concurrent calls read
// the fields without synchronization, so mutating them mid-run is a data
// race the caller must prevent, for example by configuring the Engine once
// and sharing it unchanged thereafter.
//
// With its fields left unchanged, concurrent Plan and Run calls on the same
// Engine are safe with respect to Engine state, because all per-run state
// (the run budget and progress serialization) is local to a call. Provider
// implementations and host functions reached through the engine — provider
// Describe/Translate/Fetch methods, any credential lookups behind them, and
// RetryDelay — may be called concurrently from multiple legs and runs and
// must themselves be safe for concurrent use. The Registry synchronizes its
// own registration map, but not provider internals.
type Engine struct {
	Registry      *Registry
	GlobalCeiling int
	Attempts      int
	RetryDelay    func(attempt int) time.Duration
	Concurrency   int
	// MaxRuntime bounds the elapsed wall-clock time of one Run. A positive
	// value is the engine bound (a sooner caller deadline still wins by
	// context propagation). Zero or negative means DefaultMaxRuntime, but
	// that default is applied only when the caller's context carries no
	// deadline, so a caller-supplied deadline is never silently tightened.
	// The bound is run-level: per-request HTTP client timeouts inside a
	// provider still apply to each request and neither replaces the other.
	// Expiry by this bound ends legs LegCapped with note
	// "engine runtime bound exceeded; leg stopped" (see runtimeContext);
	// caller cancellation/deadlines keep the LegCancelled semantics.
	MaxRuntime time.Duration
}

// DefaultMaxRuntime is the run bound applied when Engine.MaxRuntime is not
// positive and the caller's context has no deadline. Ten minutes is far
// beyond a well-behaved run (bounded legs, pages and retries) while still
// guaranteeing a deadline-less caller cannot hang forever on slow-trickle
// providers.
const DefaultMaxRuntime = 10 * time.Minute

// errEngineRuntimeBound is the cancellation cause for engine-bound expiry,
// distinguishing it from caller cancellation and caller deadlines.
var errEngineRuntimeBound = errors.New("engine runtime bound exceeded")

const engineRuntimeBoundNote = "engine runtime bound exceeded; leg stopped"

// runtimeBound resolves the engine timer for one run: a positive
// MaxRuntime always arms it (a sooner caller deadline still wins by
// propagation); otherwise the default arms only when the caller set no
// deadline, and zero means "no engine timer, the caller's deadline rules".
func (e *Engine) runtimeBound(ctx context.Context) time.Duration {
	bound := time.Duration(0)
	if e != nil {
		bound = e.MaxRuntime
	}
	if bound > 0 {
		return bound
	}
	if _, callerHasDeadline := ctx.Deadline(); callerHasDeadline {
		return 0
	}
	return DefaultMaxRuntime
}

// runtimeContext derives the per-run context for RunWithProgress. It uses
// context.WithCancelCause so an expiry of the engine's own bound (explicit
// MaxRuntime, or DefaultMaxRuntime when the caller set no deadline) is
// distinguishable via context.Cause from caller cancellation/deadlines,
// which propagate as their own cause.
func (e *Engine) runtimeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	derived, cancel := context.WithCancelCause(ctx)
	bound := e.runtimeBound(ctx)
	if bound <= 0 {
		return derived, func() { cancel(context.Canceled) }
	}
	timer := time.AfterFunc(bound, func() { cancel(errEngineRuntimeBound) })
	return derived, func() {
		timer.Stop()
		cancel(context.Canceled)
	}
}

func engineBoundExceeded(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errEngineRuntimeBound)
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

// WithMaxRuntime sets the run-level elapsed-time bound. A zero or negative
// value selects the documented default (see Engine.MaxRuntime).
func WithMaxRuntime(maxRuntime time.Duration) Option {
	return func(e *Engine) { e.MaxRuntime = maxRuntime }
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
//
// Plan captures each provider's descriptor, caps and TranslatedQuery at
// planning time, and Run replays the stored translation verbatim. The
// provider set must therefore be stable between Plan and Run: replacing or
// re-registering a provider key in between would feed the older translation
// to the newer provider's Fetch. Re-plan after changing the registry.
func (e *Engine) Plan(request Request) (Plan, error) {
	plan := Plan{Purpose: request.Purpose, SchemaVersion: 1, Warnings: []string{}}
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
var strictDimensions = []string{DimensionFromYear, DimensionToYear, DimensionYearRange, DimensionLanguages, DimensionOpenAccess, DimensionTypes, DimensionSort}

func dimensionRequested(dimension string, query Query) bool {
	switch dimension {
	case DimensionFromYear:
		return query.FromYear != nil
	case DimensionToYear:
		return query.ToYear != nil
	case DimensionYearRange:
		return query.FromYear != nil || query.ToYear != nil
	case DimensionLanguages:
		return len(query.Languages) > 0
	case DimensionOpenAccess:
		return query.OpenAccess
	case DimensionTypes:
		return len(query.Types) > 0
	case DimensionSort:
		return query.Sort != SortDefault && query.Sort != SortRelevance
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
	leg := PlannedLeg{Provider: key, Label: descriptor.Label, CapSource: CapSourceRequest}
	switch {
	case !descriptor.Available:
		leg.Skipped = true
		leg.SkipReason = descriptor.DisabledReason
		if leg.SkipReason == "" {
			leg.SkipReason = "provider is not available"
		}
		leg.SkipReason = cleanMessage(leg.SkipReason)
	case purpose != "" && !contains(descriptor.Purposes, purpose):
		leg.Skipped = true
		leg.SkipReason = cleanMessage("provider does not support " + purpose + " requests")
	}
	if leg.Skipped {
		return leg
	}
	leg.Cap = limit
	if max := descriptor.Capabilities.MaxRecords; max > 0 && max < leg.Cap {
		leg.Cap, leg.CapSource = max, CapSourceProviderCeiling
	}
	if ceiling := e.ceiling(); ceiling < leg.Cap {
		leg.Cap, leg.CapSource = ceiling, CapSourceEngineCeiling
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
		leg.SkipReason = cleanMessage(err.Error())
		return leg
	}
	leg.Translated = translated
	leg.Translated.Notes = cleanNotes(translated.Notes)
	return leg
}

// Resolve performs an optional known-item lookup through one registered
// provider. Adapters without identifier support are refused by capability
// rather than silently returning an empty result. The returned record
// passes through the same acceptance hygiene as a search record (see
// sanitizeRecordFields), including the Metadata bounds.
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
	record = sanitizeRecordFields(record)
	// Resolve returns a single record with no leg to note truncation on, so
	// the retained-size caps apply silently here (see runLeg for the noted
	// search path).
	truncateRecordForSize(&record)
	return record, nil
}

// Run executes a plan with one bounded, cancellable leg per provider. Provider
// failures stay on their leg; a run never discards a successful leg's records
// or claims coverage the provider did not report. As with Plan, the provider
// set must be stable between planning and running (see Plan): Run feeds the
// stored translation to whatever provider is currently registered under the
// leg's key. See RunWithProgress for run-entry revalidation of handcrafted
// plans, panic containment, and cancellation precedence.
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
// the final Result.Records is authoritative for duplicate flags. The
// Records in a Progress event are deep copies (metadata maps, author slices
// and record pointers are cloned at report time), so a callback may freely
// mutate or retain them without affecting the final Result. Callbacks
// are serialized and run synchronously; they should return promptly. See
// RunWithProgress for ordering and cancellation semantics. All fields use
// snake_case JSON keys (event, provider, records, fetched). Payloads
// written before the freeze used capitalized keys for Provider, Records
// and Fetched (and had no Event); Go's case-insensitive field matching
// still decodes those legacy payloads, and a Progress deserialized from
// one has an empty Event.
type Progress struct {
	Event    string   `json:"event"`
	Provider string   `json:"provider"`
	Records  []Record `json:"records"`
	Fetched  int      `json:"fetched"`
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
// callbacks prompt. Waiting for the progress mutex is not ctx-interruptible
// either: a leg whose callback is stuck behind another leg's callback
// proceeds only when that callback returns, even if ctx has been cancelled.
// Events for one provider preserve page order; across
// providers, interleaving follows completion order under the engine's
// concurrency bound and is not otherwise ordered. Streamed records have
// Duplicate=false at callback time because annotateDuplicates runs only at
// completion; trust the final Result.Records for duplicates.
//
// Run-entry revalidation: a handcrafted or persisted Plan is defensively
// revalidated before any leg launches, regardless of its stored digest, and
// Result.Plan carries the effective (revalidated) plan — the caller's plan
// value is not mutated. TotalLimit is clamped to [0, 1000000] (negative
// becomes 0, meaning no run cap). Legs beyond MaxProviders are marked
// skipped without launching, so a handcrafted plan cannot spawn unbounded
// goroutines. A non-skipped leg whose Cap is not positive stops capped
// without fetching. A Cap above the legitimate maximum — the smaller of the
// provider's MaxRecords (when positive), the engine ceiling and 1000000 —
// is clamped down to that maximum. A PageSize at or below zero becomes
// DefaultPageSize, and any PageSize is clamped to the provider's
// MaxPageSize (or MaxPageSize when the provider reports none). Plans
// produced by Plan already satisfy every bound, so their behavior is
// unchanged. A provider whose Describe panics during this revalidation
// fails its leg (LegFailed) without fetching.
//
// A leg waiting for a free concurrency slot selects on ctx.Done: if ctx
// ends first, the leg is LegCancelled without calling Fetch. A panic in
// Fetch, in RetryDelay, or in the progress callback is contained to its
// leg: the leg becomes LegFailed with a sanitized error (the panic value
// itself is never copied into the result, so it cannot leak credentials or
// stack dumps), any outstanding run-budget reservation for that leg is
// released, and other legs' records are preserved.
//
// Cancelling ctx stops a leg at its next page boundary or fetch error (an
// in-flight callback is not interrupted, and a page already fetched may
// still be reported); no further pages are fetched for that leg and the
// returned Result and its legs carry the cancelled status. Cancellation
// precedence: after a serve's records are accepted (and reported), the leg
// rechecks ctx before any terminal classification — complete, empty page,
// repeated or seen cursor, no-progress, page bound, or cap. If ctx is
// already done at that point the leg is LegCancelled (records retained,
// Error set) even when the same serve would otherwise have completed or
// capped the leg, and the run status agrees (RunCancelled). The same
// precedence holds at the top of the loop, where the ctx check precedes
// budget reservation, so cancellation also wins over a budget-exhaustion
// stop when both would fire. A nil callback behaves exactly like Run.
func (e *Engine) RunWithProgress(ctx context.Context, plan Plan, callback func(Progress)) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, validationPanics := e.revalidatePlanForRun(plan)
	callerCtx := ctx
	ctx, cancelRun := e.runtimeContext(ctx)
	defer cancelRun()
	result := Result{Plan: plan, Legs: make([]LegResult, len(plan.Legs)), Records: []Record{}, StartedAt: timestamp()}
	var progressMu sync.Mutex
	report := func(progress Progress) {
		if callback == nil {
			return
		}
		// Clone before taking the lock: the reporting leg owns the slice
		// until the callback runs, and keeping the copy outside the lock
		// shortens the serialized section. The callback then receives
		// records whose maps, slices and pointers share nothing with the
		// records retained for the final Result.
		progress.Records = cloneProgressRecords(progress.Records)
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
		} else if recovered, panicked := validationPanics[index]; panicked {
			now := timestamp()
			result.Legs[index].Status = LegFailed
			result.Legs[index].Error = panicProviderError(leg.Provider, recovered)
			result.Legs[index].StartedAt = now
			result.Legs[index].FinishedAt = now
		} else if leg.Cap <= 0 {
			result.Legs[index].Status = LegCapped
			result.Legs[index].Notes = appendNote(result.Legs[index].Notes, "leg cap is not positive at run entry; leg stopped capped without fetching")
		}
	}
	concurrency := 4
	if e != nil && e.Concurrency >= 1 {
		concurrency = e.Concurrency
	}
	slots := make(chan struct{}, concurrency)
	var budget *runBudget
	if plan.TotalLimit > 0 {
		budget = newRunBudget(plan.TotalLimit)
	}
	var group sync.WaitGroup
	for index, leg := range plan.Legs {
		if leg.Skipped || leg.Cap <= 0 {
			continue
		}
		if _, panicked := validationPanics[index]; panicked {
			continue
		}
		provider, ok := e.lookupProvider(leg.Provider)
		if !ok {
			result.Legs[index].Status = LegSkipped
			result.Legs[index].Notes = append(result.Legs[index].Notes, "provider is no longer registered")
			continue
		}
		group.Add(1)
		go func(index int, leg PlannedLeg, provider Provider) {
			defer group.Done()
			// Contain any panic escaping runLeg (which recovers its own
			// leg panics and returns a LegFailed result): the slot has
			// not been acquired yet on some of these paths, and on paths
			// where it has, the deferred slot release below is
			// registered before runLeg runs and still executes.
			defer func() {
				if recovered := recover(); recovered != nil {
					result.Legs[index] = panickedLegResult(leg, recovered)
				}
			}()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				if engineBoundExceeded(ctx) {
					result.Legs[index] = engineBoundLegResult(leg)
				} else {
					result.Legs[index] = cancelledLegResult(leg, ctx.Err())
				}
				return
			}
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
	// Status is judged against the caller's context, not the derived one:
	// an engine-bound expiry ends legs LegCapped, and the derived ctx being
	// done must not relabel the capped run as cancelled.
	result.Status, result.Error = runStatus(callerCtx, result.Legs)
	result.FinishedAt = timestamp()
	return result
}

// revalidatePlanForRun defensively clamps a handcrafted or persisted plan
// at run entry, regardless of its stored digest (see RunWithProgress for the
// rules). The caller's plan is not mutated: the returned plan carries a
// copied Legs slice. The second result maps a leg index to the value its
// provider's Describe panicked with during revalidation, so the caller can
// fail that leg without launching it. Plans produced by Plan already
// satisfy every bound and pass through with identical values.
func (e *Engine) revalidatePlanForRun(plan Plan) (Plan, map[int]any) {
	effective := plan
	effective.Legs = append([]PlannedLeg(nil), plan.Legs...)
	if effective.SchemaVersion > 1 {
		// A future persisted shape must not silently execute under this
		// version's semantics: skip every runnable leg (legacy 0 and
		// current 1 run normally). The loop below cleans the reasons.
		for index := range effective.Legs {
			if !effective.Legs[index].Skipped {
				effective.Legs[index].Skipped = true
				effective.Legs[index].SkipReason = fmt.Sprintf("unsupported plan schema_version %d; re-plan with this version", effective.SchemaVersion)
			}
		}
	}
	if effective.TotalLimit < 0 {
		effective.TotalLimit = 0
	} else if effective.TotalLimit > 1_000_000 {
		effective.TotalLimit = 1_000_000
	}
	panics := map[int]any{}
	engineCeiling := GlobalCeiling
	if e != nil {
		engineCeiling = e.ceiling()
	}
	for index := range effective.Legs {
		leg := &effective.Legs[index]
		// Handcrafted/persisted plans may carry raw provider text in notes
		// and skip reasons; clean both here so nothing uncleaned reaches
		// the result (Plan-produced values are already clean — idempotent).
		leg.Translated.Notes = cleanNotes(leg.Translated.Notes)
		if leg.Skipped {
			if strings.TrimSpace(leg.SkipReason) != "" {
				leg.SkipReason = cleanMessage(leg.SkipReason)
			}
			continue
		}
		if index >= MaxProviders {
			leg.Skipped = true
			leg.SkipReason = "leg dropped at run entry: plan exceeds the maximum number of providers"
			continue
		}
		legitMax := engineCeiling
		if legitMax > 1_000_000 {
			legitMax = 1_000_000
		}
		legitSource := CapSourceEngineCeiling
		maxPageSize := MaxPageSize
		if provider, ok := e.lookupProvider(leg.Provider); ok {
			descriptor, recovered := describeRecovered(provider)
			if recovered != nil {
				// Fall through with the default legitMax/maxPageSize so the
				// effective plan still carries clamped values; the leg
				// itself fails from the panics map without launching.
				panics[index] = recovered
			} else {
				if max := descriptor.Capabilities.MaxPageSize; max > 0 {
					maxPageSize = max
				}
				if max := descriptor.Capabilities.MaxRecords; max > 0 && max < legitMax {
					legitMax, legitSource = max, CapSourceProviderCeiling
				}
			}
		}
		if leg.Cap <= 0 {
			leg.Cap = 0
		} else if leg.Cap > legitMax {
			leg.Cap, leg.CapSource = legitMax, legitSource
		}
		if leg.PageSize <= 0 {
			leg.PageSize = DefaultPageSize
		}
		if leg.PageSize > maxPageSize {
			leg.PageSize = maxPageSize
		}
	}
	return effective, panics
}

func (e *Engine) lookupProvider(key string) (Provider, bool) {
	if e == nil || e.Registry == nil {
		return nil, false
	}
	return e.Registry.Provider(key)
}

// describeRecovered calls Describe and reports a panic instead of letting it
// escape a run-entry validation loop that iterates legs sequentially.
func describeRecovered(provider Provider) (descriptor Descriptor, recovered any) {
	defer func() { recovered = recover() }()
	descriptor = provider.Describe()
	return descriptor, nil
}

// panicProviderError converts a recovered panic into a leg error. The panic
// value is deliberately not copied into the message: it may carry
// credentials or other sensitive text, and a raw panic dump (let alone a
// stack trace) must never reach results or storage. Only its type is kept,
// bounded by cleanMessage like every other provider message.
func panicProviderError(provider string, recovered any) *ProviderError {
	return &ProviderError{
		Provider: provider,
		Code:     CodeProvider,
		Message:  cleanMessage(fmt.Sprintf("provider leg panicked (%T)", recovered)),
	}
}

func panickedLegResult(leg PlannedLeg, recovered any) LegResult {
	now := timestamp()
	return LegResult{
		Provider: leg.Provider, Status: LegFailed, Cap: leg.Cap, CapSource: leg.CapSource, PageSize: leg.PageSize,
		Translated: leg.Translated, Notes: append([]string(nil), leg.Translated.Notes...),
		Error: panicProviderError(leg.Provider, recovered), StartedAt: now, FinishedAt: now,
	}
}

// engineBoundLegResult is the leg outcome when the engine runtime bound
// (not the caller) ended a wait: capped with the bound note, no error.
func engineBoundLegResult(leg PlannedLeg) LegResult {
	now := timestamp()
	notes := append([]string(nil), leg.Translated.Notes...)
	notes = appendNote(notes, engineRuntimeBoundNote)
	return LegResult{
		Provider: leg.Provider, Status: LegCapped, Cap: leg.Cap, CapSource: leg.CapSource, PageSize: leg.PageSize,
		Translated: leg.Translated, Notes: notes,
		StartedAt: now, FinishedAt: now,
	}
}

func cancelledLegResult(leg PlannedLeg, cause error) LegResult {
	now := timestamp()
	return LegResult{
		Provider: leg.Provider, Status: LegCancelled, Cap: leg.Cap, CapSource: leg.CapSource, PageSize: leg.PageSize,
		Translated: leg.Translated, Notes: append([]string(nil), leg.Translated.Notes...),
		Error: AsProviderError(leg.Provider, cause), StartedAt: now, FinishedAt: now,
	}
}

// cloneProgressRecords deep-copies records for a progress event: metadata
// maps (outer and inner), author slices and the Year/OpenAccess pointers are
// cloned so callback mutation cannot reach the records retained for the
// final Result. Nil fields stay nil.
func cloneProgressRecords(records []Record) []Record {
	if records == nil {
		return nil
	}
	cloned := make([]Record, len(records))
	for index := range records {
		cloned[index] = records[index]
		if records[index].Year != nil {
			year := *records[index].Year
			cloned[index].Year = &year
		}
		if records[index].OpenAccess != nil {
			openAccess := *records[index].OpenAccess
			cloned[index].OpenAccess = &openAccess
		}
		if records[index].Authors != nil {
			authors := make([]string, len(records[index].Authors))
			copy(authors, records[index].Authors)
			cloned[index].Authors = authors
		}
		if records[index].Metadata != nil {
			metadata := make(map[string]map[string]string, len(records[index].Metadata))
			for provider, fields := range records[index].Metadata {
				if fields == nil {
					metadata[provider] = nil
					continue
				}
				inner := make(map[string]string, len(fields))
				for key, value := range fields {
					inner[key] = value
				}
				metadata[provider] = inner
			}
			cloned[index].Metadata = metadata
		}
	}
	return cloned
}

// runBudget is the shared per-run record budget. remaining counts slots not
// yet reserved or committed to an accepted record, outstanding counts slots
// reserved by in-flight serves, and committed counts slots consumed by
// accepted records, so remaining+outstanding+committed == total always and
// the sum of accepted records across legs can never exceed the run cap: a
// leg reserves slots before each acceptance serve (whether the records come
// from a fresh fetch or from the leg's oversized-page buffer) and settles
// the reservation after counting how many records it appended in that
// serve. Buffered records hold no reservation while waiting, so each
// accepted record is covered by exactly one granted reservation and
// TotalLimit stays exact.
type runBudget struct {
	mu           sync.Mutex
	total        int
	remaining    int
	outstanding  int
	committed    int
	stoppedByCap bool
	// changed is closed and replaced on every settle, broadcasting a state
	// change to legs waiting in reserve for slots to free up.
	changed chan struct{}
}

func newRunBudget(total int) *runBudget {
	return &runBudget{total: total, remaining: total, changed: make(chan struct{})}
}

// reserve takes up to want slots. When every slot is merely in-flight
// (remaining == 0 but committed < total) it waits for the next settle
// broadcast or ctx.Done and retries, instead of killing the leg on a
// transient zero. It returns zero only when the budget is truly spent
// (committed == total, which also records stoppedByCap for the caller that
// still wanted records) or when ctx ends the wait.
func (b *runBudget) reserve(ctx context.Context, want int) int {
	if want <= 0 {
		return 0
	}
	for {
		b.mu.Lock()
		if b.remaining > 0 {
			if want > b.remaining {
				want = b.remaining
			}
			b.remaining -= want
			b.outstanding += want
			b.mu.Unlock()
			return want
		}
		if b.committed >= b.total {
			// Deliberately do not latch stoppedByCap here: the caller may
			// still classify this stop as caller/engine ctx ending (which
			// wins), and BudgetExhausted must only reflect a leg actually
			// stopped by the spent cap (see markStoppedByCap).
			b.mu.Unlock()
			return 0
		}
		changed := b.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return 0
		}
	}
}

// markStoppedByCap records that a leg stopped because the run cap was
// already fully committed. Called by runLeg only on the live-ctx reserve
// path, so ctx-ended legs never flip BudgetExhausted.
func (b *runBudget) markStoppedByCap() {
	b.mu.Lock()
	b.stoppedByCap = true
	b.mu.Unlock()
}

// settle closes out one reservation: reserved slots are split into the
// accepted count (committed) and the unused remainder (back to remaining),
// then waiting legs are woken to retry. Every serve settles exactly once,
// including fetch-error and cancellation paths, so no slot leaks.
func (b *runBudget) settle(reserved, accepted int) {
	b.mu.Lock()
	b.outstanding -= reserved
	b.committed += accepted
	b.remaining += reserved - accepted
	close(b.changed)
	b.changed = make(chan struct{})
	b.mu.Unlock()
}

// isExhausted reports the truthful end-of-run state (see
// Result.BudgetExhausted): the cap was fully committed and at least one leg
// stopped because it wanted more than the spent budget allowed. It is never
// latched by a transient all-in-flight zero.
func (b *runBudget) isExhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total > 0 && b.committed >= b.total && b.stoppedByCap
}

// cursorKey is the bounded identity stored in a leg's seen-cursor set: a
// digest of the token (whose length is provider-controlled and could be
// megabytes) plus the offset, so retention per seen cursor is O(1) bytes
// regardless of token size.
type cursorKey struct {
	hash   string
	offset int
}

func cursorKeyOf(cursor Cursor) cursorKey {
	return cursorKey{hash: digest([]byte(cursor.Token)), offset: cursor.Offset}
}

func (e *Engine) runLeg(ctx context.Context, provider Provider, leg PlannedLeg, report func(Progress), budget *runBudget) (result LegResult) {
	result = LegResult{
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
	seenCursors := map[cursorKey]bool{cursorKeyOf(cursor): true}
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
	// outstandingReserve is the current serve's run-budget reservation.
	// Normal paths clear it at the inline release points below; this
	// deferred recover releases whatever remains when a panic (in Fetch,
	// in RetryDelay, or in the progress callback) unwinds the leg, and
	// converts the panic to LegFailed on this leg with records accepted
	// so far preserved. Clearing at the release points is what prevents
	// a double release after a normal release has already happened.
	outstandingReserve := 0
	serveStart := 0
	defer func() {
		if budget != nil && outstandingReserve > 0 {
			// Settle the outstanding reservation: records this serve
			// already accepted (retained on the failed leg) stay charged
			// against the run budget; the unused part returns.
			budget.settle(outstandingReserve, len(result.records)-serveStart)
			outstandingReserve = 0
		}
		if recovered := recover(); recovered != nil {
			result.Status = LegFailed
			result.Error = panicProviderError(leg.Provider, recovered)
			result.Fetched = fetched
			result.ReportedTotal = total
			result.FinishedAt = timestamp()
		}
	}()
	for {
		if ctx.Err() != nil {
			if engineBoundExceeded(ctx) {
				result.Notes = appendNote(result.Notes, engineRuntimeBoundNote)
				result.Status = LegCapped
			} else {
				result.Status = LegCancelled
				result.Error = AsProviderError(leg.Provider, ctx.Err())
			}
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
			reserve = budget.reserve(ctx, want)
			outstandingReserve = reserve
			serveStart = len(result.records)
			if reserve == 0 && want > 0 {
				switch {
				case engineBoundExceeded(ctx):
					result.Notes = appendNote(result.Notes, engineRuntimeBoundNote)
					result.Status = LegCapped
				case ctx.Err() != nil:
					result.Status = LegCancelled
					result.Error = AsProviderError(leg.Provider, ctx.Err())
				default:
					// Zero with a live ctx means the cap is truly spent.
					budget.markStoppedByCap()
					result.Notes = appendNote(result.Notes, "run record budget exhausted; leg stopped")
					result.Status = LegCapped
				}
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
					budget.settle(reserve, 0)
					outstandingReserve = 0
				}
				if engineBoundExceeded(ctx) {
					result.Notes = appendNote(result.Notes, engineRuntimeBoundNote)
					result.Status = LegCapped
				} else {
					result.Error = AsProviderError(leg.Provider, err)
					if ctx.Err() != nil {
						result.Status = LegCancelled
					} else {
						result.Status = LegFailed
					}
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
			// Sanitize before the identifier checks so a ProviderID that
			// is only controls/whitespace is dropped as identifier-less
			// and dedupe keys on the stored identity.
			record = sanitizeRecordFields(record)
			if record.Provider != "" && record.Provider != leg.Provider {
				result.Notes = appendNote(result.Notes, "corrected a conflicting record provider to the search source")
			}
			record.Provider = leg.Provider
			record.Duplicate, record.DuplicateOf = false, ""
			synthetic := strings.HasPrefix(record.ProviderID, "synthetic:sha256:")
			if synthetic {
				result.Notes = appendNote(result.Notes, "used a synthetic record fingerprint because the source identifier and DOI were missing")
			}
			if strings.TrimSpace(record.ProviderID) == "" {
				result.Notes = appendNote(result.Notes, "dropped a record without a stable provider identifier")
				continue
			}
			// Truncate before dedupe so identity is computed on the stored
			// (truncated) ProviderID: two IDs differing only beyond the cap
			// correctly collapse to one retained record.
			if truncateRecordForSize(&record) {
				result.Notes = appendNote(result.Notes, truncatedRecordNote)
			}
			identity := record.Provider + ":" + record.ProviderID
			if seenIDs[identity] {
				note := "dropped a repeated provider identifier within this source"
				if synthetic {
					note = "dropped a repeated synthetic fingerprint within this source"
				}
				result.Notes = appendNote(result.Notes, note)
				continue
			}
			seenIDs[identity] = true
			result.records = append(result.records, record)
			fetched++
		}
		pending = pending[consumed:]
		if budget != nil {
			budget.settle(reserve, len(result.records)-start)
			outstandingReserve = 0
		}
		if len(result.records) > start {
			report(Progress{Event: ProgressPage, Provider: leg.Provider, Records: append([]Record(nil), result.records[start:]...), Fetched: fetched})
		}
		batchAccepted += len(result.records) - start
		// Cancellation precedence: recheck ctx after acceptance (and after
		// reporting above), before every terminal classification below
		// (pending-at-cap, complete, empty page, repeated/seen cursor,
		// no-progress, cap, page bound). If ctx is already done, the leg
		// is cancelled with its records retained, even when this serve
		// would otherwise have completed or capped it; the loop-top ctx
		// check likewise precedes budget reservation, so cancellation
		// wins over a budget-exhaustion stop when both would fire. Engine
		// runtime-bound expiry is distinguished from caller cancellation:
		// it ends the leg capped with the bound note (records retained),
		// never as a cancellation and never as a natural completion.
		if ctx.Err() != nil {
			if engineBoundExceeded(ctx) {
				result.Notes = appendNote(result.Notes, engineRuntimeBoundNote)
				result.Status = LegCapped
			} else {
				result.Status = LegCancelled
				result.Error = AsProviderError(leg.Provider, ctx.Err())
			}
			break
		}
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
		if seenCursors[cursorKeyOf(batch.Next)] {
			result.Notes = appendNote(result.Notes, "provider returned a cursor already seen in this leg; paging stopped before coverage was exhausted")
			result.Status = LegCapped
			break
		}
		if zeroAcceptedPages >= maxConsecutiveZeroAcceptedPages {
			result.Notes = appendNote(result.Notes, fmt.Sprintf("provider made no accepted progress for %d consecutive pages; paging stopped before coverage was exhausted", zeroAcceptedPages))
			result.Status = LegCapped
			break
		}
		seenCursors[cursorKeyOf(batch.Next)] = true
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
	attempts := 2
	if e != nil && e.Attempts >= 1 {
		attempts = e.Attempts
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
	if e != nil && e.RetryDelay != nil {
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
	if e != nil && e.GlobalCeiling > 0 {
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
//
// Legacy note: a plan persisted before SchemaVersion existed decodes with
// SchemaVersion 0. The freeze digest always serializes schema_version
// (even 0), where pre-freeze digests had no such field, so ComputedDigest
// on a legacy plan differs from its stored pre-freeze digest: for
// SchemaVersion 0 plans the stored digest is unverifiable. Such plans
// still run, because Run revalidates a plan regardless of its digest.
func (p Plan) ComputedDigest() string {
	p.Digest = ""
	return planDigest(p)
}

func planDigest(plan Plan) string {
	raw, err := json.Marshal(struct {
		SchemaVersion int          `json:"schema_version"`
		Purpose       string       `json:"purpose"`
		Query         Query        `json:"query"`
		QueryText     string       `json:"query_text"`
		Legs          []PlannedLeg `json:"legs"`
		TotalLimit    int          `json:"total_limit"`
	}{plan.SchemaVersion, plan.Purpose, plan.Query, plan.QueryText, plan.Legs, plan.TotalLimit})
	if err != nil {
		return ""
	}
	return digest(raw)
}

// maxNoteRunes bounds a single leg/citation note. Notes are cleaned like
// error messages (whitespace collapsed, C0/DEL/bidi controls stripped) and
// then truncated to this length. The note count is intentionally not capped
// here: producers bound how many notes they generate, and a count cap belongs
// with the run-size budgets rather than this content hygiene.
const maxNoteRunes = 500

// cleanNotes sanitizes a provider-supplied note list (Translate output,
// handcrafted plan translations) with the same cleaning and cap as
// engine-generated notes: blanks dropped, controls stripped, each note
// truncated to maxNoteRunes, duplicates removed.
func cleanNotes(notes []string) []string {
	var cleaned []string
	for _, note := range notes {
		cleaned = appendNote(cleaned, note)
	}
	return cleaned
}

func appendNote(notes []string, note string) []string {
	note = cleanRecordText(note)
	if utf8.RuneCountInString(note) > maxNoteRunes {
		note = strings.TrimSpace(string([]rune(note)[:maxNoteRunes]))
	}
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
	maxMetadataKeyRunes        = 100
)

// Retained-size caps enforced by truncateRecordForSize on acceptance. The
// run/record caps bound counts, not bytes, so one fat record per slot could
// otherwise retain unbounded memory across a whole run. These bounds are
// generous for legitimate records (real titles, venues, types, URLs, DOIs
// and provider identifiers are far shorter; abstracts of 64K runes far
// exceed ordinary papers) while keeping the worst retained record bounded.
// Oversized values are truncated on rune boundaries, never dropped.
const (
	maxRecordTitleRunes      = 2000
	maxRecordAbstractRunes   = 65536
	maxRecordVenueRunes      = 2000
	maxRecordTypeRunes       = 2000
	maxRecordURLRunes        = 2000
	maxRecordDOIRunes        = 2000
	maxRecordProviderIDRunes = 2000
	maxRecordAuthors         = 200
	maxRecordAuthorNameRunes = 500
	truncatedRecordNote      = "truncated oversized record fields to the engine size caps"
)

// truncateRunes returns the longest prefix of value with at most limit
// runes, cutting only on rune boundaries.
func truncateRunes(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	count := 0
	for index := range value {
		if count == limit {
			return value[:index]
		}
		count++
	}
	return value
}

// truncateRecordForSize applies the retained-size caps above in place and
// reports whether anything was truncated. It changes size only: content
// cleaning (controls, URL schemes, whitespace) belongs to sanitization,
// not here.
func truncateRecordForSize(record *Record) bool {
	truncated := false
	apply := func(field *string, limit int) {
		if cut := truncateRunes(*field, limit); cut != *field {
			*field = cut
			truncated = true
		}
	}
	apply(&record.Title, maxRecordTitleRunes)
	apply(&record.Abstract, maxRecordAbstractRunes)
	apply(&record.Venue, maxRecordVenueRunes)
	apply(&record.Type, maxRecordTypeRunes)
	apply(&record.URL, maxRecordURLRunes)
	apply(&record.DOI, maxRecordDOIRunes)
	apply(&record.ProviderID, maxRecordProviderIDRunes)
	if len(record.Authors) > maxRecordAuthors {
		record.Authors = record.Authors[:maxRecordAuthors]
		truncated = true
	}
	for index := range record.Authors {
		apply(&record.Authors[index], maxRecordAuthorNameRunes)
	}
	return truncated
}

type trimmedKey struct{ key, raw string }

// metadataKeys returns the map keys trimmed, empties dropped, sorted by
// trimmed key (raw key breaks ties between keys that trim to the same
// string) so excess dropping in sanitizeMetadata is deterministic. C0/DEL
// and bidi controls are stripped from the trimmed key as well, so a key
// that becomes empty that way is dropped.
func metadataKeys[V any](values map[string]V) []trimmedKey {
	keys := make([]trimmedKey, 0, len(values))
	for raw := range values {
		if key := stripControlAndBidiRunes(strings.TrimSpace(raw)); key != "" && utf8.RuneCountInString(key) <= maxMetadataKeyRunes {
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

// SanitizeMetadata builds a NEW bounded copy of adapter-supplied metadata:
// at most maxMetadataProviders providers and maxMetadataKeysPerProvider
// fields per provider are kept (excess dropped deterministically by sorted
// key), keys are trimmed, values have whitespace collapsed to single
// spaces and C0/DEL/bidi controls stripped, and values are truncated to
// maxMetadataValueRunes. Providers or fields that contribute nothing do
// not consume the bounds. Sanitizing never fails, and an empty result is
// nil so the omitempty JSON field disappears.
//
// The engine applies these bounds on record acceptance (search runs and
// Resolve) through sanitizeRecordFields. Adapters and direct callers that
// build records outside engine acceptance — notably CitationPage paths,
// which no engine run executes — should pass Metadata through this
// function themselves so the documented bounds hold on those paths too.
func SanitizeMetadata(metadata map[string]map[string]string) map[string]map[string]string {
	return sanitizeMetadata(metadata)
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
			value := cleanRecordText(metadata[provider.raw][field.raw])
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

// stripControlAndBidiRunes removes C0 controls (< 0x20), DEL (0x7f) and the
// bidi override/isolate controls U+202A–U+202E and U+2066–U+2069 from s.
// Other characters, including ordinary letters from every script, pass
// through unchanged.
func stripControlAndBidiRunes(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
}

// cleanRecordText collapses whitespace to single spaces (dropping leading
// and trailing whitespace), then strips any remaining C0/DEL/bidi controls
// and collapses again, since stripping a control that stood between
// spaces would otherwise leave a double space.
func cleanRecordText(s string) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	return strings.Join(strings.Fields(stripControlAndBidiRunes(collapsed)), " ")
}

// sanitizeRecordFields applies content hygiene to one record being accepted
// by the engine: Title, Abstract, Venue, Type, DOI and each Authors entry
// have whitespace collapsed and C0/DEL/bidi controls stripped; URL goes
// through the http/https scheme allowlist in sanitizeRecordURL; Metadata
// is bounded by SanitizeMetadata. Length caps on the fields themselves are
// a separate budget concern and are not applied here.
//
// ProviderID is treated more narrowly — trimmed and stripped of controls
// only, with no other alteration (no case folding, no internal-whitespace
// collapsing, no prefix handling). ProviderID is an opaque identity:
// run-level deduplication keys on Provider + ":" + ProviderID, so any
// stronger normalization could merge distinct provider identities or split
// one identity across spellings, corrupting duplicate evidence. Trimming
// and control stripping only remove characters that cannot be part of a
// usable identity.
func sanitizeRecordFields(record Record) Record {
	record.Provider = stripControlAndBidiRunes(strings.TrimSpace(record.Provider))
	record.Title = cleanRecordText(record.Title)
	record.Abstract = cleanRecordText(record.Abstract)
	record.Venue = cleanRecordText(record.Venue)
	record.Type = cleanRecordText(record.Type)
	record.DOI = cleanRecordText(record.DOI)
	record.ProviderID = stripControlAndBidiRunes(strings.TrimSpace(record.ProviderID))
	record.URL = sanitizeRecordURL(record.URL)
	if record.Authors != nil {
		authors := make([]string, 0, len(record.Authors))
		for _, author := range record.Authors {
			if cleaned := cleanRecordText(author); cleaned != "" {
				authors = append(authors, cleaned)
			}
		}
		record.Authors = authors
	}
	record.Metadata = SanitizeMetadata(record.Metadata)
	return record
}

// sanitizeRecordURL cleans raw like the other record fields, then enforces
// the http/https scheme allowlist: a non-empty URL whose parsed scheme is
// not http or https (including a scheme-less value) is cleared to "" while
// the record itself is kept, as is an unparseable value carrying a
// scheme-like prefix (for example "javascript:..." with bytes url.Parse
// rejects). An unparseable value with no scheme-like prefix is kept as
// cleaned; it carries no scheme a consumer could act on.
func sanitizeRecordURL(raw string) string {
	cleaned := cleanRecordText(raw)
	if cleaned == "" {
		return ""
	}
	// Whitespace inside the scheme region (e.g. "java\tscript:") collapses
	// to a space above and would otherwise survive as an inert-looking
	// string that whitespace-stripping downstream consumers could revive
	// into a scheme. Clear it outright.
	if colon := strings.Index(cleaned, ":"); colon > 0 && strings.ContainsAny(cleaned[:colon], " \t\r\n\v\f") {
		return ""
	}
	parsed, err := url.Parse(cleaned)
	if err != nil {
		if hasSchemeLikePrefix(cleaned) {
			return ""
		}
		return cleaned
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return ""
	}
	return cleaned
}

// hasSchemeLikePrefix reports whether value begins with a URI scheme
// (a letter followed by letters, digits, '+', '-' or '.') immediately
// followed by ':'.
func hasSchemeLikePrefix(value string) bool {
	colon := strings.Index(value, ":")
	if colon <= 0 {
		return false
	}
	for i, r := range value[:colon] {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && (r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'):
		default:
			return false
		}
	}
	return true
}
