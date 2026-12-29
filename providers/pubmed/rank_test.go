package pubmed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexus-scholar/scholar-discovery/discovery"
)

func TestRankedPage(t *testing.T) {
	// Each digit is one article PMID. B represents book PMID 2 and D deletes PMID 2.
	for _, tc := range []struct {
		name, ids, xml, want string
		offset               int
		partial              bool
	}{
		{"articles", "123", "123", "123", 0, false},
		{"mixed", "123", "1B3", "123", 0, false},
		{"shuffled", "123", "3B1", "123", 0, false},
		{"shuffled articles", "123", "312", "123", 0, false},
		{"missing and deleted", "123", "31D", "13", 0, true},
		{"unexpected", "123", "4931", "1349", 0, false},
		{"duplicate detail", "123", "3B21", "1223", 0, false},
		{"duplicate search", "121", "B1", "12", 0, true},
		{"second page", "321", "1B3", "321", 3, false},
		{"empty", "123", "", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v := r.URL.Query()
				ids := strings.Split(tc.ids, "")
				if strings.HasSuffix(r.URL.Path, "esearch.fcgi") {
					if v.Get("retstart") != fmt.Sprint(tc.offset) || v.Get("sort") != "relevance" {
						t.Error(v)
					}
					fmt.Fprintf(w, `{"esearchresult":{"count":"6","idlist":["%s"]}}`, strings.Join(ids, `","`))
					return
				}
				if v.Get("id") != strings.Join(ids, ",") {
					t.Error(v)
				}
				fmt.Fprint(w, "<PubmedArticleSet>")
				for _, id := range tc.xml {
					switch id {
					case 'B':
						fmt.Fprint(w, "<PubmedBookArticle><BookDocument><PMID>2</PMID></BookDocument></PubmedBookArticle>")
					case 'D':
						fmt.Fprint(w, "<DeleteCitation><PMID>2</PMID></DeleteCitation>")
					default:
						fmt.Fprintf(w, "<PubmedArticle><MedlineCitation><PMID>%c</PMID></MedlineCitation></PubmedArticle>", id)
					}
				}
				fmt.Fprint(w, "</PubmedArticleSet>")
			}))
			defer server.Close()
			p := New(Config{BaseURL: server.URL, HTTPClient: server.Client()})
			q := queryFixture()
			q.Sort = discovery.SortRelevance
			tr, err := p.Translate(q)
			if err != nil {
				t.Fatal(err)
			}
			b, err := p.Fetch(context.Background(), tr, discovery.Cursor{Offset: tc.offset}, 3)
			if tc.xml == "" {
				if err == nil {
					t.Fatal("expected empty details failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, r := range b.Records {
				got += r.ProviderID
			}
			if got != tc.want {
				t.Errorf("got %s want %s", got, tc.want)
			}
			if b.Next.Offset != tc.offset+3 || b.HasMore != (tc.offset == 0) || b.Total == nil || *b.Total != 6 {
				t.Error("paging changed")
			}
			warnings := strings.Join(b.Warnings, " ")
			if strings.Contains(warnings, "returned details") != tc.partial || strings.Contains(warnings, "deleted citation") != strings.Contains(tc.xml, "D") {
				t.Error(warnings)
			}
		})
	}
}
