package discovery

import (
	"context"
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
}
