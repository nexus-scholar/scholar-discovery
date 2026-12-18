// Package providers composes the live provider adapters from local
// configuration. Live access stays opt-in so a local review never calls the
// network by accident.
package providers

import (
	"net/http"
	"time"

	"github.com/nexus-scholar/scholar-discovery/discovery"
	"github.com/nexus-scholar/scholar-discovery/providers/arxiv"
	"github.com/nexus-scholar/scholar-discovery/providers/biorxiv"
	"github.com/nexus-scholar/scholar-discovery/providers/crossref"
	"github.com/nexus-scholar/scholar-discovery/providers/httpx"
	"github.com/nexus-scholar/scholar-discovery/providers/openalex"
	"github.com/nexus-scholar/scholar-discovery/providers/pubmed"
	"github.com/nexus-scholar/scholar-discovery/providers/semanticscholar"
)

// Request budgets follow each provider's published access policy with room to
// spare. Every provider gets its own limiter so one slow service never delays
// another.
const (
	// arXiv asks callers to leave three seconds between API requests.
	arxivInterval = 3 * time.Second
	// Semantic Scholar's shared pool serves about one request per second.
	semanticScholarInterval = time.Second
	// OpenAlex documents a polite pool around ten requests per second.
	openAlexInterval = 250 * time.Millisecond
	// Crossref has no hard published rate; stay well inside polite use.
	crossrefInterval = 250 * time.Millisecond
	// NCBI allows 3 requests per second per IP without an API key (10 with
	// one), so one request every 333ms stays inside the anonymous budget.
	// Callers supplying a PubMed API key may override this via Intervals.
	pubmedInterval = 333 * time.Millisecond
	// bioRxiv documents no rate limit. A local-filter scan can issue dozens of
	// pages per Fetch, so pace it like the anonymous NCBI budget: one request
	// every 333ms is polite and keeps a rare-term scan from bursting.
	biorxivInterval = 333 * time.Millisecond
)

// Config takes credential lookups rather than values so a key saved in
// installation settings applies without restarting the process. Presence is
// reported by the adapters, never the value.
type Config struct {
	Live           bool
	OpenAlexAPIKey func() string
	PubMedAPIKey   func() string
	// PubMedTool is the E-utilities tool name sent to NCBI. NCBI expects
	// tool to be a registered value; empty uses the adapter default.
	PubMedTool            string
	SemanticScholarAPIKey func() string
	ContactEmail          func() string
	HTTPClient            *http.Client
	// Timeout, when positive, is applied to each provider's HTTP client
	// copy. The caller's client is never mutated; when zero, a caller
	// supplied client's timeout is kept and a nil client gets the default.
	Timeout time.Duration
	// BaseURLs overrides a provider's base URL by provider key (for
	// example "crossref"). Empty values use the adapter default and
	// unknown keys are ignored, matching Intervals. Values pass through
	// httpx.NormalizeBaseURL in each adapter: trailing slashes are
	// trimmed and cleartext http is upgraded to https except for
	// loopback hosts.
	BaseURLs map[string]string
	// Intervals overrides the minimum interval between requests by provider key.
	// A zero interval disables the local throttle for that provider.
	Intervals map[string]time.Duration
}

func New(config Config) *discovery.Registry {
	interval := func(key string, fallback time.Duration) time.Duration {
		if value, ok := config.Intervals[key]; ok {
			return value
		}
		return fallback
	}
	return discovery.NewRegistry(
		openalex.New(openalex.Config{
			Enabled: config.Live, APIKey: config.OpenAlexAPIKey, BaseURL: config.BaseURLs["openalex"],
			HTTPClient: budgeted(config.HTTPClient, interval("openalex", openAlexInterval), config.Timeout),
		}),
		crossref.New(crossref.Config{
			Enabled: config.Live, Mailto: config.ContactEmail, BaseURL: config.BaseURLs["crossref"],
			HTTPClient: budgeted(config.HTTPClient, interval("crossref", crossrefInterval), config.Timeout),
		}),
		semanticscholar.New(semanticscholar.Config{
			Enabled: config.Live, APIKey: config.SemanticScholarAPIKey, BaseURL: config.BaseURLs["semanticscholar"],
			HTTPClient: budgeted(config.HTTPClient, interval("semanticscholar", semanticScholarInterval), config.Timeout),
		}),
		arxiv.New(arxiv.Config{
			Enabled: config.Live, BaseURL: config.BaseURLs["arxiv"],
			HTTPClient: budgeted(config.HTTPClient, interval("arxiv", arxivInterval), config.Timeout),
		}),
		pubmed.New(pubmed.Config{
			Enabled: config.Live, APIKey: config.PubMedAPIKey, Tool: config.PubMedTool, ContactEmail: config.ContactEmail, BaseURL: config.BaseURLs["pubmed"],
			HTTPClient: budgeted(config.HTTPClient, interval("pubmed", pubmedInterval), config.Timeout),
		}),
		// bioRxiv is registered last and opts out of the implicit plan; it
		// runs only when a protocol or caller names it.
		biorxiv.New(biorxiv.Config{
			Enabled: config.Live, BaseURL: config.BaseURLs["biorxiv"],
			HTTPClient: budgeted(config.HTTPClient, interval("biorxiv", biorxivInterval), config.Timeout),
		}),
	)
}

const defaultHTTPTimeout = 20 * time.Second

// budgeted copies the caller's client and gives the copy its own rate-limited
// transport, leaving the original client untouched for every other provider.
// A positive timeout replaces the copy's timeout; zero keeps the caller's
// timeout (or the default when no client was supplied).
func budgeted(base *http.Client, interval, timeout time.Duration) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: defaultHTTPTimeout}
	}
	client := *base
	if timeout > 0 {
		client.Timeout = timeout
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = httpx.Throttle(transport, interval)
	return &client
}
