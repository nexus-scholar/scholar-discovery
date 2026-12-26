package identity

import (
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestFill(t *testing.T) {
	for _, r := range []discovery.Record{{ProviderID: "native", Title: "Study"}, {ProviderID: "10.1/a", Title: "Study"}, {}, {Title: "..."}} {
		want := r.ProviderID
		Fill(&r)
		if r.ProviderID != want {
			t.Fatalf("got %q, want %q", r.ProviderID, want)
		}
	}
	base := discovery.Record{Provider: "source", Title: strings.Repeat("Long title ", 200)}
	a, b, c := base, base, base
	c.Abstract = "Distinct abstract"
	Fill(&a)
	Fill(&b)
	Fill(&c)
	if !strings.HasPrefix(a.ProviderID, "synthetic:sha256:") || len(a.ProviderID) != len("synthetic:sha256:")+64 || a.ProviderID != b.ProviderID || a.ProviderID == c.ProviderID {
		t.Fatalf("unexpected fingerprints %q %q %q", a.ProviderID, b.ProviderID, c.ProviderID)
	}
}
