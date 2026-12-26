package crossref

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestSearchIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, author string
		year, want, hints           int
	}{
		{"missing DOI", "", "", "Chen", 2023, 2, 0},
		{"author only", "", "", "Chen", 2021, 2, 1},
		{"year only", "", "", "Rossi", 2023, 2, 0},
		{"distinct DOI", "10.1000/a", "10.1000/b", "Rossi", 2021, 2, 0},
		{"repeated DOI", "10.1000/a", "10.1000/A", "Chen", 2023, 1, 0},
		{"exact replay", "", "", "Rossi", 2021, 1, 0},
	} {
		for _, size := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/page-size-%d", tc.name, size), func(t *testing.T) {
				item := func(doi, author string, year int) string {
					return fmt.Sprintf(`{"DOI":%q,"title":["Weed mapping"],"author":[{"family":%q}],"issued":{"date-parts":[[%d]]}}`, doi, author, year)
				}
				a, b := item(tc.first, "Rossi", 2021), item(tc.second, tc.author, tc.year)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					items, next := a+","+b, ""
					if size == 1 {
						switch r.URL.Query().Get("cursor") {
						case "*":
							items, next = a, "second"
						case "second":
							items = b
						default:
							t.Error("unexpected cursor")
							w.WriteHeader(400)
							return
						}
					}
					fmt.Fprintf(w, `{"status":"ok","message-type":"work-list","message":{"total-results":2,"next-cursor":%q,"items":[%s]}}`, next, items)
				}))
				defer server.Close()
				engine := discovery.NewEngine(discovery.NewRegistry(New(Config{Enabled: true, BaseURL: server.URL})))
				plan, err := engine.Plan(discovery.Request{Purpose: discovery.PurposeHarvest, Query: discovery.Query{Concepts: []discovery.Concept{{Terms: []string{"weed mapping"}}}}, Limit: 10, PageSize: size})
				if err != nil {
					t.Fatal(err)
				}
				result := engine.Run(context.Background(), plan)
				leg := result.Legs[0]
				if result.Status != discovery.RunSucceeded || len(result.Records) != tc.want || leg.Fetched != tc.want || result.DuplicateCount != tc.hints {
					t.Fatalf("got %d records, %d hints, want %d and %d, status %s, notes %v", len(result.Records), result.DuplicateCount, tc.want, tc.hints, result.Status, leg.Notes)
				}
				notes := strings.Join(leg.Notes, " ")
				if strings.Contains(notes, "across pages") || strings.Contains(notes, "dropped") != (tc.want == 1) || strings.Contains(notes, "synthetic") != (tc.first == "") {
					t.Fatalf("notes %v", leg.Notes)
				}
				for i, r := range result.Records {
					if r.Provider != Key || r.ProviderID == "" || (tc.first != "" && r.ProviderID != []string{tc.first, tc.second}[i]) {
						t.Fatalf("identity %+v", r)
					}
				}
				if tc.hints == 1 && result.Records[1].DuplicateOf != Key+":"+result.Records[0].ProviderID {
					t.Fatal("wrong duplicate reference")
				}
			})
		}
	}
}

func TestMissingDOIAndUnusableTitleHasNoIdentity(t *testing.T) {
	if got := (crossrefItem{}).record().ProviderID; got != "" {
		t.Fatalf("empty item received ID %q", got)
	}
}
