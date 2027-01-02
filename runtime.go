package agentsystem

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Features that a system can need. SPEC.md says what each one means.
var Features = []string{
	"send", "request", "delegate", "contact_rules", "offline_delivery", "owner_messages", "loop_limit",
	"tools", "tool_deny", "tool_ask", "work_status", "results", "schedules", "events",
	"budget_tokens", "budget_cost", "models", "effort", "skills",
	"conversations", "urgent", "expires", "people", "count", "creation",
}

// Safeguards protect people. A runtime must meet them exactly, or the person
// who installs the system must accept the difference.
var Safeguards = []string{"contact_rules", "tool_deny", "tool_ask", "budget_tokens", "budget_cost", "loop_limit", "conversations", "people"}

const (
	Exact       = "exact"
	Approximate = "approximate"
	None        = "none"
)

// Runtime states what one runtime supports. The conformance tests check it.
type Runtime struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion" enum:"agent-system-spec/v1alpha1"`
	Kind       string `json:"kind" yaml:"kind" enum:"Runtime"`
	Name       string `json:"name" yaml:"name"`
	// Tested is the version of the runtime that the statement is about.
	Tested   string             `json:"tested" yaml:"tested"`
	Features map[string]Support `json:"features" yaml:"features"`
	// Extensions that the runtime understands.
	Extensions []string `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}
type Support struct {
	Level string `json:"level" yaml:"level" enum:"exact,approximate,none"`
	// Note says what differs. Anything but exact needs one.
	Note string `json:"note,omitempty" yaml:"note,omitempty"`
}

func ParseRuntime(data []byte) (Runtime, error) {
	var r Runtime
	if err := decode(data, &r); err != nil {
		return r, err
	}
	for k, s := range r.Features {
		if !slices.Contains(Features, k) {
			return r, fmt.Errorf("features: unknown feature %q", k)
		}
		if s.Level != Exact && s.Note == "" {
			return r, fmt.Errorf("features.%s: say what differs", k)
		}
	}
	return r, nil
}

// Support is the level of one feature. A feature that is not listed is not supported.
func (r Runtime) Support(feature string) Support {
	if s, ok := r.Features[feature]; ok {
		return s
	}
	return Support{Level: None, Note: "not listed by the runtime"}
}

// Needs lists the features that a system uses, each with where it is used first.
func (sys System) Needs() map[string]string {
	needs := map[string]string{"owner_messages": "every agent"}
	need := func(feature, where string) {
		if _, ok := needs[feature]; !ok {
			needs[feature] = where
		}
	}
	if sys.size() > 1 || len(sys.Groups) > 0 {
		need("contact_rules", "agents")
	}
	if len(sys.Groups) > 0 {
		need("count", "agents."+slices.Min(slices.Collect(maps.Keys(sys.Groups))))
	}
	if len(sys.People) > 0 {
		need("people", "people")
	}
	budget := func(b *Budget, where string) {
		if b != nil && b.Tokens > 0 {
			need("budget_tokens", where)
		}
		if b != nil && b.CostUSD > 0 {
			need("budget_cost", where)
		}
	}
	budget(sys.Budget, "budget")
	entries := slices.Concat(slices.Collect(maps.Keys(sys.Agents)), slices.Collect(maps.Keys(sys.Groups)))
	slices.Sort(entries)
	for _, k := range entries {
		a, where := sys.Agent(k), "agents."+k
		if a.Count != nil {
			need("count", where)
		}
		if c := a.Communication; c != nil {
			for feature, to := range map[string][]string{"send": c.Send, "request": c.Request, "delegate": c.Delegate} {
				if len(to) > 0 {
					need(feature, where)
					need("offline_delivery", where)
					need("loop_limit", where)
				}
			}
			if len(c.Delegate) > 0 {
				need("work_status", where)
			}
		}
		if len(a.Capabilities) > 0 {
			need("tools", where)
		}
		for _, c := range a.Capabilities {
			for tool := range sys.Capabilities[c].Tools {
				switch sys.Effect(k, c, tool) {
				case "deny":
					need("tool_deny", where)
				case "ask":
					need("tool_ask", where)
				}
			}
			switch p := a.Permissions[c]; {
			case p.Default == "deny" || len(p.Deny) > 0:
				need("tool_deny", where)
			case p.Default == "ask":
				need("tool_ask", where)
			}
		}
		if a.Result != nil {
			need("results", where)
		}
		if a.Model != "" {
			need("models", where)
		}
		if a.Effort != "" {
			need("effort", where)
		}
		if len(a.Skills) > 0 {
			need("skills", where)
		}
		if a.Creation != nil {
			need("creation", where)
		}
		budget(a.Budget, where)
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Triggers)) {
		if sys.Triggers[k].Schedule != nil {
			need("schedules", "triggers."+k)
		} else {
			need("events", "triggers."+k)
		}
		x, where := sys.Triggers[k], "triggers."+k
		if x.Title != "" {
			need("work_status", where)
		}
		if x.Conversation != "" {
			need("conversations", where)
		}
		if x.Urgent {
			need("urgent", where)
		}
		if x.Expires != "" {
			need("expires", where)
		}
	}
	return needs
}

// Finding is a difference between what a system needs and what a runtime does.
type Finding struct {
	Feature string `json:"feature"`
	Level   string `json:"level"`
	Where   string `json:"where"`
	Note    string `json:"note"`
	// Blocks stops the deployment.
	Blocks bool `json:"blocks"`
}

func (f Finding) String() string {
	word := "differs"
	if f.Blocks {
		word = "blocked"
	}
	return fmt.Sprintf("%s: %s (%s, used by %s): %s", word, f.Feature, f.Level, f.Where, f.Note)
}

// Compare finds what a runtime cannot do for a system. Missing features always
// block. An approximate safeguard blocks until the local file accepts it.
func (r Runtime) Compare(sys System, l Local) []Finding {
	var out []Finding
	needs := sys.Needs()
	for _, k := range Features {
		where, needed := needs[k]
		s := r.Support(k)
		if !needed || s.Level == Exact {
			continue
		}
		accepted := s.Level == Approximate && (!slices.Contains(Safeguards, k) || slices.Contains(l.Accept, k))
		out = append(out, Finding{Feature: k, Level: s.Level, Where: where, Note: s.Note, Blocks: !accepted})
	}
	for _, k := range sys.RequiredExtensions {
		if !slices.Contains(r.Extensions, k) {
			out = append(out, Finding{Feature: "extension " + k, Level: None, Where: "required_extensions", Note: "the runtime does not understand it", Blocks: true})
		}
	}
	return out
}

// Blocked joins the findings that stop a deployment into one error.
func Blocked(findings []Finding) error {
	var lines []string
	for _, f := range findings {
		if f.Blocks {
			lines = append(lines, f.String())
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("this system cannot be deployed here:\n%s", strings.Join(lines, "\n"))
}

// Rules names the feature that each rule of SPEC.md belongs to.
var Rules = map[string]string{
	"MSG-1": "contact_rules", "MSG-2": "request", "MSG-3": "offline_delivery", "MSG-4": "offline_delivery", "MSG-5": "send", "MSG-6": "send", "MSG-7": "loop_limit", "MSG-8": "urgent", "MSG-9": "expires",
	"CONV-1": "conversations", "CONV-2": "conversations", "CONV-3": "conversations",
	"WORK-1": "work_status", "WORK-2": "work_status", "WORK-3": "results", "WORK-4": "delegate",
	"TOOL-1": "tools", "TOOL-2": "tool_deny", "TOOL-3": "tool_ask", "TOOL-4": "tool_ask", "TOOL-5": "tools",
	"OWN-1": "owner_messages", "OWN-2": "owner_messages", "PEOPLE-1": "people", "PEOPLE-2": "people",
	"GROUP-1": "count", "GROUP-2": "count", "GROUP-3": "count", "NEW-1": "creation", "NEW-2": "creation", "NEW-3": "creation",
	"TRIG-1": "schedules", "TRIG-2": "schedules", "TRIG-3": "schedules", "TRIG-4": "events",
	"BUD-1": "budget_tokens", "BUD-2": "budget_cost", "CHG-1": "",
}
