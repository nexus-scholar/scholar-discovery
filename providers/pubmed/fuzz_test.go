// Fuzz target for PubMed XML parsing and custom element-text extraction.
//
// Plain `go test ./...` runs only the seed corpus below as fast unit tests.
// Full fuzzing is manual and offline, for example:
//
//	go test ./providers/pubmed/ -run '^$' -fuzz FuzzPubmedArticleXML -fuzztime 30s
package pubmed

import (
	"encoding/xml"
	"testing"
)

func FuzzPubmedArticleXML(f *testing.F) {
	// Seeds reuse the real fixture snippets (same package tests).
	f.Add(detailsFixture)
	f.Add(bookFixture)
	f.Add(partialDetailsFixture)
	f.Add(`<PubmedArticleSet><PubmedArticle><MedlineCitation><PMID>1</PMID><Article><ArticleTitle>Multispectral <i>weed</i> segmentation</ArticleTitle><Abstract><AbstractText Label="BACKGROUND">Weeds are <b>hard</b> to segment.</AbstractText></Abstract></Article></MedlineCitation></PubmedArticle></PubmedArticleSet>`)
	f.Add(``)

	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > 1<<20 {
			return
		}
		// Mirror the production details() path: the error envelope is
		// tried first, then the article set (richText/abstractText run
		// elementText during unmarshal).
		var errorDocument errorEnvelope
		_ = xml.Unmarshal([]byte(data), &errorDocument)

		var set articleSet
		if err := xml.Unmarshal([]byte(data), &set); err != nil {
			return
		}
		for _, article := range set.Articles {
			_ = article.record()
		}
		for _, book := range set.Books {
			_ = book.record()
		}
	})
}
