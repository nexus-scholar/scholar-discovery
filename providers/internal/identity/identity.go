// Package identity supplies non-resolvable IDs for built-in adapters.
package identity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

// Fill runs after mapping, including native ID and DOI fallback. Fingerprint
// the full mapped content so exact replays still stop, without equating
// papers merely because their titles or duplicate-review keys match.
func Fill(r *discovery.Record) {
	if r.ProviderID != "" || discovery.TitleKey(r.Title) == "" {
		return
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	r.ProviderID = fmt.Sprintf("synthetic:sha256:%x", sha256.Sum256(raw))
}
