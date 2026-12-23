package agentteam

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func example(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("examples", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// read parses any kind of example, as the command line does.
func read(t *testing.T, name, text string) error {
	switch {
	case strings.HasSuffix(name, ".quality.yaml"):
		team, err := Parse([]byte(example(t, strings.Replace(name, ".quality.", ".team.", 1))))
		if err != nil {
			return err
		}
		_, err = team.ParseQuality([]byte(text))
		return err
	case strings.HasSuffix(name, ".local.yaml"):
		_, err := ParseLocal([]byte(text))
		return err
	}
	_, err := Parse([]byte(text))
	return err
}

func TestExamplesAndInvalidDocuments(t *testing.T) {
	files, _ := filepath.Glob("examples/*.yaml")
	if len(files) < 5 {
		t.Fatal("examples are missing")
	}
	for _, f := range files {
		name := filepath.Base(f)
		if err := read(t, name, example(t, name)); err != nil {
			t.Error(name, err)
		}
	}
	var cases []struct{ Why, File, Replace, With string }
	raw, _ := os.ReadFile("testdata/invalid.json")
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		text := example(t, c.File)
		if changed := strings.Replace(text, c.Replace, c.With, 1); changed == text {
			t.Errorf("%s: nothing replaced", c.Why)
		} else if err := read(t, c.File, changed); err == nil {
			t.Errorf("%s: accepted", c.Why)
		}
	}
}

func TestResolveFillsParametersOnce(t *testing.T) {
	team, err := Parse([]byte(example(t, "operations.team.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	l := Local{Parameters: map[string]any{"language": "French"}, Models: map[string]Model{"strong": {Provider: "p", Model: "m"}},
		Capabilities: map[string]Binding{"crm": {Native: map[string]any{"app": "crm"}}}}
	got, err := team.Resolve(l)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agents["lead"].Instructions != "Plan the day and answer in French." || got.Triggers["weekly"].Message != "Summarize the week in French." || !strings.Contains(got.Agent("desk").Instructions, "Write {{name}} where") {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(team.Agents["lead"].Instructions, "{{language}}") {
		t.Fatal("the original changed")
	}
	// A value is text, never another placeholder.
	free, _ := Parse([]byte(strings.Replace(example(t, "office.team.yaml"), "entry:", "  other: {type: string, default: secret}\nentry:", 1)))
	files := map[string]Binding{"files": {Native: map[string]any{"app": "storage"}}}
	once, err := free.Resolve(Local{Parameters: map[string]any{"company": "{{other}}"}, Capabilities: files})
	if err != nil || !strings.Contains(once.Agents["manager"].Instructions, "{{other}}") {
		t.Fatal(err, once.Agents["manager"].Instructions)
	}
	for why, bad := range map[string]Local{
		"missing model": {Capabilities: l.Capabilities}, "missing capability": {Models: l.Models},
		"wrong option":   {Models: l.Models, Capabilities: l.Capabilities, Parameters: map[string]any{"language": "Dutch"}},
		"unknown value":  {Models: l.Models, Capabilities: l.Capabilities, Parameters: map[string]any{"x": 1}},
		"unlisted tool":  {Models: l.Models, Capabilities: map[string]Binding{"crm": {Native: map[string]any{"a": 1}, Tools: map[string]string{"drop": "x"}}}},
		"extra binding":  {Models: l.Models, Capabilities: map[string]Binding{"crm": l.Capabilities["crm"], "mail": l.Capabilities["crm"]}},
		"required value": {},
	} {
		x := team
		if why == "required value" {
			x, bad.Capabilities = free, files
		}
		if _, err := x.Resolve(bad); err == nil {
			t.Error("accepted", why)
		}
	}
}

func TestEffectsAndContacts(t *testing.T) {
	team, err := Parse([]byte(example(t, "operations.team.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][4]string{{"desk", "crm", "find_customer", "allow"}, {"desk", "crm", "delete_customer", "ask"}, {"desk", "crm", "export_customers", "deny"}, {"desk", "crm", "other", "deny"}, {"lead", "crm", "find_customer", "deny"}} {
		if got := team.Effect(c[0], c[1], c[2]); got != c[3] {
			t.Error(c, got)
		}
	}
	for _, c := range []struct {
		from, action, to string
		ok               bool
	}{{"lead", "delegate", "desk", true}, {"desk", "send", "lead", false}, {"desk", "request", Owner, true}, {"desk", "delegate", Owner, false}, {"lead", "send", "lead", false}, {"lead", "send", "nobody", false}, {Owner, "send", "lead", false}} {
		if team.MayContact(c.from, c.action, c.to) != c.ok {
			t.Error(c)
		}
	}
	if desk := team.Agent("desk"); desk.Result == nil || !slices.Equal(desk.Skills, []string{"tidy"}) || desk.Name != "desk" {
		t.Fatalf("%+v", desk)
	}
}

func TestCompareBlocksMissingSafeguards(t *testing.T) {
	team, _ := Parse([]byte(example(t, "operations.team.yaml")))
	needs := team.Needs()
	for _, f := range Features {
		if _, ok := needs[f]; !ok {
			t.Error("the example does not use", f)
		}
	}
	full := Runtime{Name: "full", Features: map[string]Support{}}
	for _, f := range Features {
		full.Features[f] = Support{Level: Exact}
	}
	if got := full.Compare(team, Local{}); len(got) != 0 {
		t.Fatal(got)
	}
	full.Features["tool_ask"] = Support{Level: Approximate, Note: "asks for every tool"}
	full.Features["effort"] = Support{Level: Approximate, Note: "ignored by some models"}
	delete(full.Features, "schedules")
	got := full.Compare(team, Local{})
	if len(got) != 3 || !got[0].Blocks || got[0].Feature != "tool_ask" || !got[1].Blocks || got[1].Feature != "schedules" || got[2].Blocks {
		t.Fatal(got)
	}
	// A person can accept a difference, never a gap.
	got = full.Compare(team, Local{Accept: []string{"tool_ask", "schedules"}})
	if got[0].Blocks || !got[1].Blocks || Blocked(got) == nil {
		t.Fatal(got)
	}
	team.RequiredExtensions = []string{"ai.apteva"}
	if got = full.Compare(team, Local{}); !got[len(got)-1].Blocks {
		t.Fatal(got)
	}
	minimal, _ := Parse([]byte(example(t, "minimal.team.yaml")))
	if n := minimal.Needs(); len(n) != 1 {
		t.Fatal(n)
	}
}

func TestSchemaAccepts(t *testing.T) {
	s := Schema{"type": "object", "additionalProperties": false, "required": []any{"path"}, "properties": map[string]any{
		"path": map[string]any{"type": "string", "minLength": 1}, "n": map[string]any{"type": "integer", "minimum": 0, "maximum": 5},
		"tags": map[string]any{"type": "array", "maxItems": 2, "items": map[string]any{"type": "string", "enum": []any{"a", "b"}}}}}
	if err := s.check(true); err != nil {
		t.Fatal(err)
	}
	for text, ok := range map[string]bool{`{"path":"x"}`: true, `{"path":"x","n":5,"tags":["a"]}`: true, `{}`: false, `{"path":""}`: false, `{"path":1}`: false,
		`{"path":"x","n":1.5}`: false, `{"path":"x","n":6}`: false, `{"path":"x","tags":["c"]}`: false, `{"path":"x","tags":["a","b","a"]}`: false, `{"path":"x","z":1}`: false, `[]`: false} {
		var v any
		_ = json.Unmarshal([]byte(text), &v)
		if err := s.Accepts(v); (err == nil) != ok {
			t.Error(text, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, name := range []string{"minimal.team.yaml", "operations.team.yaml"} {
		b, _ := os.ReadFile("examples/" + name)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		team, err := Parse(b)
		if err != nil {
			return
		}
		// What was read can be written and read again.
		out, err := Marshal(team)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(out); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		team.Needs()
	})
}
