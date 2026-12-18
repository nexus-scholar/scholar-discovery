package discovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

const messyControls = "\x00\x01\x07\x1f\x7f"

func assertNoControls(t *testing.T, field, value string) {
	t.Helper()
	for _, r := range value {
		if r < 0x20 || r == 0x7f || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			t.Fatalf("%s still contains control/bidi rune %U: %q", field, r, value)
		}
	}
}

func TestSanitizeRecordFieldsStripsControlsPerField(t *testing.T) {
	record := sanitizeRecordFields(Record{
		Provider:   "test",
		ProviderID: " \x00/W1\x7f ",
		Title:      "Hello\x00World \u202E\tNext\x7fLine",
		DOI:        " 10.1000/ABC\x04 ",
		Abstract:   "Abs\x01tract \u2066 with\u202A controls",
		Venue:      " Jour\x02nal\u202E ",
		Type:       "arti\x03cle",
		URL:        "https://example.org/a\x00b",
		Authors:    []string{" \x00Ada\u202E ", "  \t ", "\tBob\x7f"},
		Metadata: map[string]map[string]string{
			"test": {"k": "v\x00alue \u202E here"},
		},
	})
	// ProviderID is identity: only trimmed and control-stripped, never
	// case-folded or otherwise normalized, so dedupe keys are preserved.
	if record.ProviderID != "/W1" {
		t.Fatalf("ProviderID = %q, want %q", record.ProviderID, "/W1")
	}
	if record.Title != "HelloWorld NextLine" {
		t.Fatalf("Title = %q", record.Title)
	}
	if record.DOI != "10.1000/ABC" {
		t.Fatalf("DOI = %q, want case preserved with controls stripped", record.DOI)
	}
	if record.Abstract != "Abstract with controls" {
		t.Fatalf("Abstract = %q", record.Abstract)
	}
	if record.Venue != "Journal" {
		t.Fatalf("Venue = %q", record.Venue)
	}
	if record.Type != "article" {
		t.Fatalf("Type = %q", record.Type)
	}
	if record.URL != "https://example.org/ab" {
		t.Fatalf("URL = %q", record.URL)
	}
	if len(record.Authors) != 2 || record.Authors[0] != "Ada" || record.Authors[1] != "Bob" {
		t.Fatalf("Authors = %+v, want empties dropped and entries cleaned", record.Authors)
	}
	if got := record.Metadata["test"]["k"]; got != "value here" {
		t.Fatalf("Metadata value = %q", got)
	}
	for field, value := range map[string]string{
		"Title": record.Title, "DOI": record.DOI, "Abstract": record.Abstract,
		"Venue": record.Venue, "Type": record.Type, "URL": record.URL,
		"ProviderID": record.ProviderID,
	} {
		assertNoControls(t, field, value)
	}
	for _, author := range record.Authors {
		assertNoControls(t, "Authors", author)
	}
	if got := sanitizeRecordFields(Record{ProviderID: "1"}); got.Authors != nil {
		t.Fatalf("nil Authors became %+v, want nil preserved", got.Authors)
	}
}

func TestSanitizeRecordFieldsURLSchemeAllowlist(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{"https kept", "https://example.org/paper", "https://example.org/paper"},
		{"http kept", "http://example.org/paper", "http://example.org/paper"},
		{"uppercase scheme kept", "HTTPS://example.org/paper", "HTTPS://example.org/paper"},
		{"empty stays empty", "", ""},
		{"javascript cleared", "javascript:alert(1)", ""},
		{"mixed case javascript cleared", "JaVaScRiPt:alert(1)", ""},
		{"data cleared", "data:text/html;base64,PHNjcmlwdD4=", ""},
		{"ftp cleared", "ftp://example.org/paper", ""},
		{"mailto-like cleared", "mailto:a@example.org", ""},
		{"scheme-less cleared", "example.org/paper", ""},
		{"protocol-relative cleared", "//example.org/paper", ""},
		{"controls before scheme cleaned then kept", "\x01https://example.org/paper", "https://example.org/paper"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := sanitizeRecordFields(Record{ProviderID: "1", Title: "T", URL: tc.url})
			if record.URL != tc.want {
				t.Fatalf("URL %q sanitized to %q, want %q (record must be kept)", tc.url, record.URL, tc.want)
			}
		})
	}
}

func TestRunAcceptanceSanitizesRecordFieldsAndMetadata(t *testing.T) {
	long := strings.Repeat("é", 250)
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{{
			ProviderID: " 1\x00 ",
			Title:      "Messy\u202E Title",
			Abstract:   "Abs\x01tract",
			Venue:      "Ven\x7fue",
			Type:       "arti\x02cle",
			DOI:        " 10.1/ABC\x03 ",
			URL:        "javascript:alert(1)",
			Authors:    []string{" Ada\x00 ", " "},
			Metadata: map[string]map[string]string{
				"open": {"k": "a\x00b \u202E c", "long": long},
			},
		}}, Total: intPointer(1)},
	)
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 1 {
		t.Fatalf("record lost at acceptance: %+v", result)
	}
	record := result.Records[0]
	if record.ProviderID != "1" || record.Title != "Messy Title" || record.Abstract != "Abstract" ||
		record.Venue != "Venue" || record.Type != "article" || record.DOI != "10.1/ABC" ||
		record.URL != "" || len(record.Authors) != 1 || record.Authors[0] != "Ada" {
		t.Fatalf("accepted record not sanitized: %+v", record)
	}
	if got := record.Metadata["open"]["k"]; got != "ab c" {
		t.Fatalf("metadata value = %q", got)
	}
	if got := utf8.RuneCountInString(record.Metadata["open"]["long"]); got != maxMetadataValueRunes {
		t.Fatalf("metadata long value runes = %d, want %d", got, maxMetadataValueRunes)
	}
}

func TestRunAcceptanceDropsControlOnlyIDAndDedupesCleanedID(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100},
		Batch{Records: []Record{
			{ProviderID: "\x00\x01", Title: "No usable id"},
			{ProviderID: " 2 ", Title: "Kept"},
			{ProviderID: "2", Title: "Duplicate after cleaning"},
		}, Total: intPointer(3)},
	)
	engine := testEngine(provider)
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	result := engine.Run(context.Background(), plan)
	if len(result.Records) != 1 || result.Records[0].ProviderID != "2" || result.Records[0].Title != "Kept" {
		t.Fatalf("acceptance identity handling wrong: %+v", result.Records)
	}
}

func TestEngineResolveSanitizesFieldsAndMetadata(t *testing.T) {
	fake := NewFake(Record{
		ProviderID: "W1",
		Title:      "Resolved\x00 Title\u202E",
		URL:        "data:text/html,hi",
		DOI:        "10.1/ABC\x01",
		Authors:    []string{" Ada\x7f "},
		Metadata: map[string]map[string]string{
			"fake": {"license": strings.Repeat("x", 300), "k": "a\x00b"},
		},
	})
	engine := testEngine(fake)
	record, err := engine.Resolve(context.Background(), "fake", Identifier{ProviderID: "W1"})
	if err != nil {
		t.Fatal(err)
	}
	if record.Title != "Resolved Title" || record.URL != "" || record.DOI != "10.1/ABC" ||
		len(record.Authors) != 1 || record.Authors[0] != "Ada" {
		t.Fatalf("resolved record not sanitized: %+v", record)
	}
	if got := utf8.RuneCountInString(record.Metadata["fake"]["license"]); got != maxMetadataValueRunes {
		t.Fatalf("resolved metadata not bounded: %d runes", got)
	}
	if got := record.Metadata["fake"]["k"]; got != "ab" {
		t.Fatalf("resolved metadata value = %q", got)
	}
	// The exported wrapper is the same logic engine acceptance uses.
	if got := SanitizeMetadata(map[string]map[string]string{" fake\x00 ": {" k\x01 ": " v\x02 "}}); got["fake"]["k"] != "v" {
		t.Fatalf("SanitizeMetadata = %+v", got)
	}
	if got := SanitizeMetadata(nil); got != nil {
		t.Fatalf("SanitizeMetadata(nil) = %+v, want nil", got)
	}
}

func TestFakeResolveAndCitationPageSanitizeMetadata(t *testing.T) {
	messy := map[string]map[string]string{
		"fake": {"k": "a\x00b \u202E c", "long": strings.Repeat("y", 400)},
	}
	fake := NewFake(Record{ProviderID: "W1", Title: "T", Metadata: messy})
	record, err := fake.Resolve(context.Background(), Identifier{ProviderID: "W1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := record.Metadata["fake"]["k"]; got != "ab c" {
		t.Fatalf("Fake.Resolve metadata = %q", got)
	}
	if got := utf8.RuneCountInString(record.Metadata["fake"]["long"]); got != maxMetadataValueRunes {
		t.Fatalf("Fake.Resolve long metadata runes = %d, want %d", got, maxMetadataValueRunes)
	}

	fake.CitationPages = map[string][]CitationBatch{
		DirectionBackward: {{
			Records: []Record{{ProviderID: "W2", Title: "Cited", Metadata: messy}},
		}},
	}
	batch, err := fake.CitationPage(context.Background(), CitationRequest{
		Seed: Identifier{ProviderID: "W1"}, Direction: DirectionBackward,
	}, Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 1 || batch.Records[0].Metadata["fake"]["k"] != "ab c" {
		t.Fatalf("Fake.CitationPage records not sanitized: %+v", batch.Records)
	}
}

func TestCleanMessageStripsControlsAndCapsRunes(t *testing.T) {
	if got := cleanMessage("\x00hello\u202E \tworld\x7f "); got != "hello world" {
		t.Fatalf("cleanMessage = %q", got)
	}
	if got := cleanMessage(messyControls + "\u2066\u202E"); got != "provider request failed" {
		t.Fatalf("control-only cleanMessage = %q, want fallback", got)
	}
	long := cleanMessage(strings.Repeat("é", 400))
	if got := utf8.RuneCountInString(long); got != 300 {
		t.Fatalf("cleanMessage long runes = %d, want 300", got)
	}
	// ProviderError normalization goes through the same cleaning.
	failure := AsProviderError("p", errors.New("bad\x00 news\u202E here"))
	if failure.Message != "bad news here" {
		t.Fatalf("AsProviderError message = %q", failure.Message)
	}
}

func TestPlanLegSkipReasonGoesThroughCleanMessage(t *testing.T) {
	disabled := testProvider("closed", Capabilities{MaxPageSize: 10, MaxRecords: 10})
	disabled.descriptor.Available = false
	disabled.descriptor.DisabledReason = "no\u202E credentials\x00 here"
	engine := testEngine(disabled)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery()})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Legs[0].Skipped || plan.Legs[0].SkipReason != "no credentials here" {
		t.Fatalf("disabled skip reason not cleaned: %+v", plan.Legs[0])
	}

	unavailable := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 10})
	unavailable.translate = func(Query) (TranslatedQuery, error) {
		return TranslatedQuery{}, errors.New("cannot\x01 translate\u2066 this")
	}
	plan, err = testEngine(unavailable).Plan(Request{Purpose: PurposeHarvest, Query: testQuery()})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Legs[0].Skipped || plan.Legs[0].SkipReason != "cannot translate this" {
		t.Fatalf("translate skip reason not cleaned: %+v", plan.Legs[0])
	}
}

func TestAppendNoteCleansAndCapsLength(t *testing.T) {
	notes := appendNote(nil, " a\x00 note\u202E here ")
	if len(notes) != 1 || notes[0] != "a note here" {
		t.Fatalf("appendNote cleaned = %+v", notes)
	}
	notes = appendNote(notes, "a note here")
	if len(notes) != 1 {
		t.Fatalf("appendNote dedupe after cleaning failed: %+v", notes)
	}
	long := appendNote(nil, strings.Repeat("é", 600))
	if len(long) != 1 || utf8.RuneCountInString(long[0]) != maxNoteRunes {
		t.Fatalf("appendNote long = %d runes, want %d", utf8.RuneCountInString(long[0]), maxNoteRunes)
	}
	if got := appendNote(nil, "\x00\u202E"); got != nil {
		t.Fatalf("control-only note appended: %+v", got)
	}
}

// dirtyNotesProvider returns control-laden, overlong Translate notes.
type dirtyNotesProvider struct{ descriptor Descriptor }

func (p *dirtyNotesProvider) Describe() Descriptor { return p.descriptor }
func (p *dirtyNotesProvider) Translate(query Query) (TranslatedQuery, error) {
	return TranslatedQuery{
		Provider: p.descriptor.Key, Query: query.Boolean(),
		Notes: []string{"bad\x00note\u202E " + strings.Repeat("x", 600), "   ", "ok note"},
	}, nil
}
func (p *dirtyNotesProvider) Fetch(context.Context, TranslatedQuery, Cursor, int) (Batch, error) {
	return Batch{Records: []Record{{ProviderID: "d1", Title: "Dirty"}}, Total: intPointer(1)}, nil
}

func TestPlanCleansTranslatedNotes(t *testing.T) {
	provider := &dirtyNotesProvider{descriptor: Descriptor{
		Key: "dirty", Label: "dirty", Version: "test-v1", Available: true,
		Purposes: []string{PurposeHarvest}, Credential: "not_required",
		Capabilities: Capabilities{MaxPageSize: 100, MaxRecords: 100},
	}}
	engine := testEngine(provider)
	plan, err := engine.Plan(Request{Purpose: PurposeHarvest, Providers: []string{"dirty"}, Query: testQuery(), Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	notes := plan.Legs[0].Translated.Notes
	if len(notes) == 0 {
		t.Fatal("expected cleaned notes to survive")
	}
	for _, note := range notes {
		assertNoControls(t, "translated note", note)
		if utf8.RuneCountInString(note) > maxNoteRunes {
			t.Fatalf("translated note not capped: %d runes", utf8.RuneCountInString(note))
		}
	}
	found := false
	for _, note := range notes {
		if note == "ok note" {
			found = true
		}
	}
	if !found {
		t.Fatalf("clean note lost in %+v", notes)
	}
	result := engine.Run(context.Background(), plan)
	for _, note := range result.Legs[0].Notes {
		assertNoControls(t, "leg note", note)
	}
}

func TestRunCleansHandcraftedSkipReason(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 100, MaxRecords: 100},
		Batch{Records: []Record{{ProviderID: "x1", Title: "X"}}, Total: intPointer(1)})
	engine := testEngine(provider)
	plan := Plan{Legs: []PlannedLeg{{
		Provider: "open", Cap: 5, CapSource: "request", PageSize: 10,
		Skipped: true, SkipReason: "tampered\x00reason\u202E " + strings.Repeat("s", 600),
		Translated: TranslatedQuery{Provider: "open", Notes: []string{"raw\x01note" + strings.Repeat("n", 600)}},
	}}}
	result := engine.Run(context.Background(), plan)
	for _, note := range result.Legs[0].Notes {
		assertNoControls(t, "handcrafted leg note", note)
		if utf8.RuneCountInString(note) > maxNoteRunes {
			t.Fatalf("handcrafted note not capped: %d runes", utf8.RuneCountInString(note))
		}
	}
	joined := strings.Join(result.Legs[0].Notes, " ")
	if !strings.Contains(joined, "tamperedreason") {
		t.Fatalf("cleaned skip reason lost: %+v", result.Legs[0].Notes)
	}
}

func TestSanitizeMetadataCapsKeyLength(t *testing.T) {
	longKey := strings.Repeat("k", maxMetadataKeyRunes+50)
	cleaned := sanitizeMetadata(map[string]map[string]string{
		"prov": {longKey: "dropped", "ok": "kept"},
	})
	if _, present := cleaned["prov"][longKey]; present {
		t.Fatalf("oversized metadata key retained: %+v", cleaned)
	}
	if cleaned["prov"]["ok"] != "kept" {
		t.Fatalf("short key lost: %+v", cleaned)
	}
}

func TestSanitizeRecordFieldsCleansProviderAndWhitespaceSchemeURL(t *testing.T) {
	record := sanitizeRecordFields(Record{
		Provider:   "evil\x00prov\u202E",
		ProviderID: "w1",
		URL:        "java\tscript:alert(1)",
	})
	if record.Provider != "evilprov" {
		t.Fatalf("Provider = %q, want cleaned %q", record.Provider, "evilprov")
	}
	if record.URL != "" {
		t.Fatalf("URL = %q, want cleared whitespace-scheme URL", record.URL)
	}
}
