package openclaw

import (
	"encoding/json"
	"slices"
	"testing"

	spec "github.com/apteva/agent-system-spec"
)

func TestCron(t *testing.T) {
	for _, c := range []struct {
		s    spec.Schedule
		want []string
		zone string
	}{
		{spec.Schedule{Every: "hour", At: "00:07"}, []string{"7 * * * *"}, "UTC"},
		{spec.Schedule{Every: "day", At: "09:05"}, []string{"5 9 * * *"}, "UTC"},
		{spec.Schedule{Every: "week", On: []string{"sunday", "monday"}, At: "18:30"}, []string{"30 18 * * 1,0"}, "UTC"},
		{spec.Schedule{Every: "month", Day: 28, At: "00:00"}, []string{"0 0 28 * *"}, "UTC"},
		{spec.Schedule{Every: "day", At: "09:05", Timezone: "Europe/Paris"}, []string{"5 9 * * *"}, "Europe/Paris"},
		{spec.Schedule{Every: "1m"}, []string{"*/1 * * * *"}, "UTC"},
		{spec.Schedule{Every: "15m"}, []string{"*/15 * * * *"}, "UTC"},
		// No hour comes twice in UTC.
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "Europe/Paris"}, []string{"7 * * * *"}, "UTC"},
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "Asia/Kolkata"}, []string{"37 * * * *"}, "UTC"},
		{spec.Schedule{Every: "hour", At: "00:07", Timezone: "America/St_Johns"}, []string{"37 * * * *"}, "UTC"},
		// February has its last day instead.
		{spec.Schedule{Every: "month", Day: 30, At: "08:00"}, []string{"0 8 30 1,3-12 *", "0 8 L 2 *"}, "UTC"},
		{spec.Schedule{Every: "month", Day: 31, At: "08:00"}, []string{"0 8 L * *"}, "UTC"},
	} {
		if err := c.s.Validate(); err != nil {
			t.Fatal(err)
		}
		if got, zone := cron(c.s); !slices.Equal(got, c.want) || zone != c.zone {
			t.Errorf("%v: %v %s instead of %v %s", c.s, got, zone, c.want, c.zone)
		}
	}
}

// OpenClaw refuses to run an agent whose list of tools names none that exists.
func TestToolsOfAnAgent(t *testing.T) {
	sys, err := spec.Parse([]byte(`apiVersion: agent-system-spec/v1alpha1
kind: System
name: Team
agents:
  lead: {instructions: Lead., communication: {request: [desk], delegate: [desk]}}
  desk: {instructions: Work.}
  clock: {instructions: Tell the time.}
`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := compose(sys, spec.Local{Models: map[string]spec.Model{"default": {Provider: "example", Model: "example"}}}, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Plugins struct{ Slots struct{ Memory string } }
		Agents  struct {
			Entries map[string]struct {
				Tools struct{ Allow, Deny []string }
			}
		}
	}
	if err := json.Unmarshal(out["openclaw.json"], &config); err != nil {
		t.Fatal(err)
	}
	if config.Plugins.Slots.Memory != "none" {
		t.Error("the conversations of an agent share a memory")
	}
	lead, desk, clock := config.Agents.Entries["lead"].Tools, config.Agents.Entries["desk"].Tools, config.Agents.Entries["clock"].Tools
	if !slices.Equal(lead.Allow, []string{"ask", "cancel", "hand_over"}) || !slices.Equal(desk.Allow, []string{"reply", "tell_owner"}) || clock.Allow != nil || !slices.Equal(clock.Deny, []string{"*"}) {
		t.Errorf("lead %v, desk %v, clock %v", lead, desk, clock)
	}
}
