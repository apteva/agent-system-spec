package agentsystem

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const swarm = `
apiVersion: agent-system-spec/v1alpha1
kind: System
name: Swarm
people:
  pilot: {description: Watches the flight}
  medic: {}
agents:
  lead:
    instructions: Ask the pilot before you start.
    communication: {send: [drone, "drone-2"], request: ["@pilot", "@medic"], delegate: [drone]}
    capabilities: [map]
    permissions: {map: {ask: [draw], approver: "@pilot"}}
    creation: {agents: [drone], max: 2}
  drone:
    count: 2
    template: flyer
    capabilities: [flight]
    communication: {send: [lead, drone]}
templates: {flyer: {instructions: Search your sector.}}
capabilities:
  map: {tools: {draw: {}}}
  flight: {tools: {fly: {}}}
limits: {agents: 5}
`

func flying(t *testing.T, change func(*Local)) System {
	t.Helper()
	sys, err := Parse([]byte(swarm))
	if err != nil {
		t.Fatal(err)
	}
	native := Binding{Native: map[string]any{"app": "x"}}
	l := Local{Capabilities: map[string]Binding{"map": native, "flight": {MCP: &MCP{URL: "http://drone-{{member}}.local/mcp", TokenEnv: "DRONE_{{member}}"}}}}
	if change != nil {
		change(&l)
	}
	out, err := sys.Resolve(l)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGroupsBecomeAgents(t *testing.T) {
	sys := flying(t, func(l *Local) { l.Counts = map[string]int{"drone": 3} })
	if g := sys.Groups["drone"].Members; !slices.Equal(g, []string{"drone-1", "drone-2", "drone-3"}) || len(sys.Agents) != 4 || sys.GroupOf("drone-3") != "drone" || sys.GroupOf("lead") != "" {
		t.Fatal(g, sys.Agents)
	}
	if a := sys.Agent("drone-3"); !strings.HasPrefix(a.Instructions, "Search your sector.\n\nYou are drone-3") || a.Name != "drone-3" || a.Count != nil {
		t.Fatalf("%+v", a)
	}
	for _, c := range []struct {
		from, action, to string
		ok               bool
	}{{"lead", "send", "drone", true}, {"lead", "send", "drone-3", true}, {"lead", "request", "drone", false}, {"drone-1", "send", "drone", true}, {"drone-1", "send", "drone-2", true},
		{"drone-1", "send", "drone-1", false}, {"drone-1", "send", "lead", true}, {"drone", "send", "lead", false}, {"lead", "send", "drone-4", false}} {
		if sys.MayContact(c.from, c.action, c.to) != c.ok {
			t.Error(c)
		}
	}
	if sys.Effect("drone-2", "flight", "fly") != "allow" || sys.Effect("drone-2", "map", "draw") != "deny" {
		t.Error("the rights of a group are not those of its agents")
	}
	more, err := sys.Add("drone", "scout", "Fly ahead.")
	if err != nil || more.GroupOf("scout") != "drone" || !strings.HasSuffix(more.Agent("scout").Instructions, "Fly ahead.") || !more.MayContact("lead", "send", "scout") || len(sys.Agents) != 4 {
		t.Fatal(err, more.Groups)
	}
	for why, x := range map[string][2]string{"a taken name": {"drone", "lead"}, "the name of the group": {"drone", "drone"}, "an odd name": {"drone", "No name"}, "no group": {"lead", "x"}, "too many": {"drone", "drone-9"}} {
		if _, err := more.Add(x[0], x[1], ""); err == nil {
			t.Error("accepted", why)
		}
	}
	less := more.Without("scout")
	if less.MayContact("lead", "send", "scout") || len(less.Groups["drone"].Members) != 3 || len(more.Groups["drone"].Members) != 4 {
		t.Error("the agent is still there")
	}
}

func TestEveryAgentOfAGroupHasItsOwnConnection(t *testing.T) {
	l := Local{Capabilities: map[string]Binding{"flight": {MCP: &MCP{URL: "http://drone-{{member}}.local/mcp", TokenEnv: "DRONE_{{member}}"}}}}
	sys := flying(t, nil)
	sys, _ = sys.Add("drone", "scout", "")
	for agent, want := range map[string]string{"drone-2": "http://drone-2.local/mcp", "scout": "http://drone-scout.local/mcp"} {
		if got := l.For(sys, agent).Capabilities["flight"].MCP.URL; got != want {
			t.Error(got)
		}
	}
	if !strings.Contains(l.Capabilities["flight"].MCP.URL, each) || !slices.Equal(l.Each(), []string{"flight"}) {
		t.Error("the local file changed")
	}
	// One agent alone has no number.
	x, _ := Parse([]byte(swarm))
	own := Binding{MCP: &MCP{URL: "http://{{member}}"}}
	if _, err := x.Resolve(Local{Capabilities: map[string]Binding{"flight": own, "map": own}}); err == nil || !strings.Contains(err.Error(), "lead is a single agent") {
		t.Error(err)
	}
}

func TestPeopleWithoutAnAccountAreTheOwner(t *testing.T) {
	sys := flying(t, func(l *Local) { l.People = map[string]Account{"medic": {Native: map[string]any{"user": 2}}} })
	if sys.MayContact("lead", "request", "@pilot") || !sys.MayContact("lead", "request", "@medic") || sys.MayContact("lead", "send", "@medic") || sys.MayContact("lead", "delegate", "@medic") {
		t.Error("wrong contacts", sys.Agents["lead"].Communication)
	}
	if sys.Approver("lead", "map") != Owner || !strings.Contains(sys.Agents["lead"].Instructions, "@owner is also @pilot") || strings.Contains(sys.Agents["lead"].Instructions, "@medic") {
		t.Error(sys.Approver("lead", "map"), sys.Agents["lead"].Instructions)
	}
	if _, ok := flying(t, nil).Needs()["people"]; ok {
		t.Error("a system for one person needs no people")
	}
	both := flying(t, func(l *Local) {
		l.People = map[string]Account{"medic": {Native: map[string]any{"user": 2}}, "pilot": {Native: map[string]any{"user": 3}}}
	})
	if both.Approver("lead", "map") != "@pilot" || both.Needs()["people"] == "" {
		t.Error("the pilot is gone")
	}
}

func TestConversationsComeFromEvents(t *testing.T) {
	for _, c := range []struct {
		value any
		want  string
	}{{"42", "customer=42"}, {42, "customer=42"}, {42.0, "customer=42"}, {" Ann Lee ", "customer=Ann Lee"}, {"", ""}, {nil, ""}, {4.5, ""}, {true, ""}, {strings.Repeat("x", 201), ""}, {"a\nb", ""}, {map[string]any{}, ""}} {
		got, err := Conversation("customer", map[string]any{"customer": c.value})
		if got != c.want || (err == nil) != (c.want != "") {
			t.Error(c.value, got, err)
		}
	}
	if got, err := Conversation("", nil); got != "" || err != nil {
		t.Error(got, err)
	}
}

func TestSchedulesInMinutes(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 7, 30, 0, time.UTC)
	for every, want := range map[string]string{"1m": "09:08", "15m": "09:15", "30m": "09:30", "7m": "", "60m": "", "015m": "", "0m": ""} {
		s := Schedule{Every: every}
		if got := s.Next(now); want == "" && (s.Validate() == nil || !got.IsZero()) || want != "" && (s.Validate() != nil || got.Format("15:04") != want) {
			t.Error(every, got, s.Validate())
		}
	}
	if (Schedule{Every: "15m", At: "09:00"}).Validate() == nil || (Schedule{Every: "day"}).Validate() == nil {
		t.Error("accepted")
	}
	at := time.Date(2026, 12, 28, 9, 15, 0, 0, time.UTC)
	if got := (Schedule{Every: "15m"}).Next(at); !got.Equal(at.Add(15 * time.Minute)) {
		t.Error(got)
	}
	if d, err := Duration("3d"); err != nil || d != 72*time.Hour {
		t.Error(d, err)
	}
}
