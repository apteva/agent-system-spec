package agentsystem

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSystems(t *testing.T) {
	for _, name := range []string{"office", "minimal", "evolution"} {
		raw, e := os.ReadFile("examples/" + name + ".agents.yaml")
		if e != nil {
			t.Fatal(e)
		}
		v, e := Parse(raw)
		if e != nil {
			t.Fatal(e)
		}
		body, e := v.YAML()
		if e != nil {
			t.Fatal(e)
		}
		j, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		for _, doc := range []string{body, string(j)} {
			got, e := Parse([]byte(doc))
			if e != nil || !reflect.DeepEqual(got, v) {
				t.Fatal(got, e)
			}
		}
		if name == "office" && v.Resolve("file-manager").Mode != "cautious" {
			t.Fatal("template defaults")
		}
	}
}
func TestInvalid(t *testing.T) {
	raw, e := os.ReadFile("examples/invalid.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []string
	if e = json.Unmarshal(raw, &cases); e != nil {
		t.Fatal(e)
	}
	for _, part := range cases {
		doc := "apiVersion: agentsystem/v1alpha1\nkind: System\nname: Project\n"
		if !strings.HasPrefix(part, "agents:") {
			doc += "agents: {}\n"
		}
		if _, e := Parse([]byte(doc + part)); e == nil {
			t.Error(part)
		}
	}
}

func TestLimitsAndTemplateAuthority(t *testing.T) {
	if _, e := Parse(make([]byte, MaxBytes+1)); e == nil {
		t.Fatal("oversized document accepted")
	}
	zero, defaultLevel := 0, 50
	s := System{Templates: map[string]Agent{"staff": {Instructions: "Help", Proactivity: &defaultLevel, Capabilities: []string{"files"}, Permissions: map[string]PermissionSet{"files": {Default: "allow"}}}}, Agents: map[string]Agent{"reader": {Template: "staff", Proactivity: &zero}}}
	a := s.Resolve("reader")
	if a.Name != "reader" || a.Instructions != "Help" || *a.Proactivity != 0 || len(a.Capabilities) != 0 || len(a.Permissions) != 0 {
		t.Fatal(a)
	}
}

func TestCommunication(t *testing.T) {
	raw, e := os.ReadFile("examples/office.agents.yaml")
	if e != nil {
		t.Fatal(e)
	}
	s, e := Parse(raw)
	if e != nil {
		t.Fatal(e)
	}
	if !s.CommunicationEnabled() || (System{}).CommunicationEnabled() {
		t.Fatal("activation")
	}
	if edges := s.Relationships(); !reflect.DeepEqual(edges, []Relationship{{From: "manager", To: "file-manager", Actions: []string{"delegate"}}}) {
		t.Fatal(edges)
	}
	s.Policies.Communication = "allow"
	if !s.CanInitiate("manager", "publish", "file-manager") || s.CanInitiate("manager", "reply", "file-manager") || s.CanInitiate("manager", "send", "manager") || s.CanInitiate("unknown", "send", "manager") {
		t.Fatal("invalid permission")
	}
}

func TestScenario(t *testing.T) {
	raw, _ := os.ReadFile("examples/office.agents.yaml")
	s, e := Parse(raw)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile("examples/review.scenario.yaml")
	c, e := s.ParseScenario(b)
	if e != nil {
		t.Fatal(e)
	}
	s.Scenarios = map[string]Scenario{"review": c}
	text, e := s.YAML()
	if e != nil {
		t.Fatal(e)
	}
	parsed, e := Parse([]byte(text))
	if e != nil || !reflect.DeepEqual(parsed.Scenarios, s.Scenarios) {
		t.Fatal(e, text)
	}
	for _, bad := range []string{"unknown: true", "clock: bad", "limits: {duration: -1s}", "expect: [{critical: true}]", "expect: [{tool_called: {tool: x}, edge: {count: 0}}]", "script: [{agent: ghost, action: send}]", "scope: {group: missing}", "mocks: {search: {fail: no, returns: true}}"} {
		if _, e = s.ParseScenario([]byte("input: {agent: manager, message: Test}\n" + bad + "\n" + func() string {
			if strings.HasPrefix(bad, "expect:") {
				return ""
			}
			return "expect: [{edge: {count: 0}}]"
		}())); e == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestEvolutionPolicy(t *testing.T) {
	raw, e := os.ReadFile("examples/minimal.agents.yaml")
	if e != nil {
		t.Fatal(e)
	}
	base := string(raw) + "\n"
	d, e := Parse(raw)
	if e != nil {
		t.Fatal(e)
	}
	p := d.EvolutionPolicy()
	if p.Mode != "approval" || *p.Verification.PassRate != DefaultPassRate || p.Verification.Memory != MemoryNone || p.Verification.Mode != "scripted" || p.Verification.RunsPerScenario("scripted") != 1 || p.Verification.RunsPerScenario("simulated") != DefaultModelRepetitions || p.Verification.AllowRegressions {
		t.Fatal(p)
	}
	d, e = Parse([]byte(base + "evolution: {mode: approval, allowed_changes: [instructions], protected: [permissions], verification: {pass_rate: 0, repetitions: 2}}"))
	if e != nil || *d.EvolutionPolicy().Verification.PassRate != 0 || d.EvolutionPolicy().Verification.Repetitions != 2 {
		t.Fatal(e)
	}
	for _, change := range []string{"mode: automatic", "mode: always", "mode: approval, verification: {pass_rate: 101}", "mode: approval, verification: {scenarios: missing}", "mode: approval, verification: {repetitions: 21}", "mode: approval, allowed_changes: [unknown]", "mode: approval, allowed_changes: [permissions], protected: [permissions]"} {
		if _, e := Parse([]byte(base + "evolution: {" + change + "}")); e == nil {
			t.Fatal(change)
		}
	}
	if _, e := Parse([]byte(base + "policies: {max_agents: 0}")); e == nil {
		t.Fatal("excess agents")
	}
}

func TestScenarioInputs(t *testing.T) {
	raw, _ := os.ReadFile("examples/office.agents.yaml")
	s, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile("examples/events.scenario.yaml")
	c, err := s.ParseScenario(b)
	if err != nil || len(c.Timeline) != 1 || c.Script[1].AfterInput != 2 {
		t.Fatal(err, c)
	}
	for _, bad := range []string{"{kind: webhook, source: orders}", "{kind: message}", "{kind: agent_message, from: ghost, message: test}", "{kind: approval, decision: approve, topic: write}", "{message: test, after: -1s}"} {
		if _, err := s.ParseScenario([]byte("input: " + bad + "\nexpect: [{edge: {count: 0}}]")); err == nil {
			t.Fatal(bad)
		}
	}
	c.Expect[1].Observed.AfterInput = 3
	if s.ValidateScenario(c) == nil {
		t.Fatal("missing input accepted")
	}
}

func TestInlineFixture(t *testing.T) {
	system := System{APIVersion: Version, Kind: "System", Name: "Demo", Agents: map[string]Agent{"manager": {}}}
	input := `{"input":{"kind":"driver","topic":"event","agent":"manager","one_way":true},"scope":{"agents":["manager"]},"expect":[{"probe":{"kind":"completion","id":"done"}},{"probe":{"kind":"http","id":"check","status":200}}]}`
	c, err := system.ParseScenario([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	system.Scenarios = map[string]Scenario{"driver": c}
	if system.Validate() == nil {
		t.Fatal("external driver embedded in project")
	}
	for _, pair := range [][2]string{{"driver", "activation"}, {"check", "done"}, {"completion", "duration"}, {"200", "900"}, {"true", "false"}, {`"topic"`, `"command"`}, {`["manager"]`, `[]`}} {
		if _, err = system.ParseScenario([]byte(strings.Replace(input, pair[0], pair[1], 1))); err == nil {
			t.Fatalf("accepted %v", pair)
		}
	}
}
