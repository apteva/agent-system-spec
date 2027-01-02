package apteva

import (
	"encoding/json"
	"testing"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

func TestWorkTriggerDocument(t *testing.T) {
	sys, err := spec.Parse([]byte(`apiVersion: agent-system-spec/v1alpha1
kind: System
name: Invitations
entry: planner
agents:
  planner: {instructions: Draft invitations.}
triggers:
  venue:
    agent: planner
    title: Venue
    message: Ask for the address.
    schedule: {once: "2030-01-03T09:00:00+01:00"}
    due: "2030-01-03T12:00:00Z"
  review:
    agent: planner
    title: Review
    message: Check invitations.
    schedule: {every: day, at: "09:00", timezone: Europe/Paris}
`))
	if err != nil {
		t.Fatal(err)
	}
	s := sys.Triggers["venue"].Schedule
	start := s.Next(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	if start.Format(time.RFC3339) != "2030-01-03T08:00:00Z" || !s.Next(start).IsZero() {
		t.Fatal(start)
	}
	files, err := Build(sys, spec.Local{Models: map[string]spec.Model{spec.DefaultModel: {Provider: "openai", Model: "test"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	var output struct{ Triggers map[string]spec.Trigger }
	if err := json.Unmarshal(files["system.json"], &output); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(sys.Triggers)
	after, _ := json.Marshal(output.Triggers)
	if string(before) != string(after) {
		t.Fatalf("triggers changed: %s", after)
	}
}
