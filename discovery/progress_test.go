package discovery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRunWithProgressReportsAcceptedPages(t *testing.T) {
	engine := NewEngine(NewRegistry(NewFake(
		Record{ProviderID: "1", Title: "First"},
		Record{ProviderID: "2", Title: "Second"},
	)))
	plan, err := engine.Plan(Request{
		Purpose:  PurposeExploratory,
		Query:    Query{Concepts: []Concept{{Terms: []string{"science"}}}},
		PageSize: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []Progress
	result := engine.RunWithProgress(context.Background(), plan, func(event Progress) {
		events = append(events, event)
	})
	if result.Status != RunSucceeded || len(result.Records) != 2 || len(events) != 2 {
		t.Fatalf("result = %#v, events = %#v", result, events)
	}
	if events[0].Provider != "fake" || events[0].Fetched != 1 || events[1].Fetched != 2 || events[1].Records[0].ProviderID != "2" {
		t.Fatalf("unexpected events: %#v", events)
	}
	for _, event := range events {
		if event.Event != ProgressPage || event.Event == "" {
			t.Fatalf("event = %q, want %q", event.Event, ProgressPage)
		}
		if event.Provider == "" {
			t.Fatalf("event without provider: %#v", event)
		}
		for _, record := range event.Records {
			if record.Duplicate {
				t.Fatalf("streamed record duplicate-annotated before completion: %#v", event)
			}
		}
	}
}

func TestProgressEventJSON(t *testing.T) {
	raw, err := json.Marshal(Progress{Event: ProgressPage, Provider: "fake", Fetched: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"event":"page"`) || strings.Contains(string(raw), `"Event":`) {
		t.Fatalf("marshaled progress = %s, want lowercase event key only", raw)
	}
	if !strings.Contains(string(raw), `"Provider":"fake"`) || !strings.Contains(string(raw), `"Fetched":1`) {
		t.Fatalf("marshaled progress = %s, want existing capitalized keys unchanged", raw)
	}
	var legacy Progress
	if err := json.Unmarshal([]byte(`{"Provider":"fake","Fetched":1}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Event != "" || legacy.Provider != "fake" || legacy.Fetched != 1 {
		t.Fatalf("legacy progress = %#v, want empty Event", legacy)
	}
}
