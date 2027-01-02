package agentsystem

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Local says what the names in a system mean on one installation. It holds no
// secrets, only the names of environment variables that hold them.
type Local struct {
	APIVersion   string             `json:"apiVersion" yaml:"apiVersion" enum:"agent-system-spec/v1alpha1"`
	Kind         string             `json:"kind" yaml:"kind" enum:"Local"`
	Parameters   map[string]any     `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	Models       map[string]Model   `json:"models,omitempty" yaml:"models,omitempty"`
	Capabilities map[string]Binding `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	// People says who somebody is on this installation. Without an entry, it is
	// the owner.
	People map[string]Account `json:"people,omitempty" yaml:"people,omitempty"`
	// Counts replaces how many agents a group has at the start.
	Counts map[string]int `json:"counts,omitempty" yaml:"counts,omitempty"`
	// Accept lists features that may work approximately on this runtime.
	Accept     []string   `json:"accept,omitempty" yaml:"accept,omitempty"`
	Extensions Extensions `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// DefaultModel is the name of the model for agents that name none.
const DefaultModel = "default"

type Model struct {
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
	// URL is needed for a provider that the runtime does not know.
	URL    string `json:"url,omitempty" yaml:"url,omitempty"`
	KeyEnv string `json:"key_env,omitempty" yaml:"key_env,omitempty"`
}

// Account is a person as the runtime knows them, for example a user number.
type Account struct {
	Native map[string]any `json:"native" yaml:"native"`
}

// Binding connects a capability to an MCP server, or to something that only
// this runtime has.
type Binding struct {
	MCP *MCP `json:"mcp,omitempty" yaml:"mcp,omitempty"`
	// Native is read by the runtime, for example the name of an installed app.
	Native map[string]any `json:"native,omitempty" yaml:"native,omitempty"`
	// Tools maps names of the agent system file to other names on this installation.
	Tools map[string]string `json:"tools,omitempty" yaml:"tools,omitempty"`
}
type MCP struct {
	URL     string   `json:"url,omitempty" yaml:"url,omitempty"`
	Command string   `json:"command,omitempty" yaml:"command,omitempty"`
	Args    []string `json:"args,omitempty" yaml:"args,omitempty"`
	// Env names variables that the server may read.
	Env []string `json:"env,omitempty" yaml:"env,omitempty"`
	// TokenEnv names the variable with the bearer token for the URL.
	TokenEnv string `json:"token_env,omitempty" yaml:"token_env,omitempty"`
}

// ParseLocal reads a local file. Resolve checks it against a system.
func ParseLocal(data []byte) (Local, error) {
	var l Local
	if err := decode(data, &l); err != nil {
		return l, err
	}
	for k, b := range l.Capabilities {
		if (b.MCP == nil) == (b.Native == nil) {
			return l, fmt.Errorf("capabilities.%s: set either mcp or native", k)
		}
		if m := b.MCP; m != nil && (m.URL == "") == (m.Command == "") {
			return l, fmt.Errorf("capabilities.%s: an MCP server has either a url or a command", k)
		}
	}
	for _, f := range l.Accept {
		if !slices.Contains(Features, f) {
			return l, fmt.Errorf("accept: unknown feature %q", f)
		}
	}
	return l, nil
}

// ToolName is the name of a tool on this installation.
func (l Local) ToolName(capability, tool string) string {
	if name := l.Capabilities[capability].Tools[tool]; name != "" {
		return name
	}
	return tool
}

// Resolve checks that a local file fits a system, and returns the system with its
// parameters filled in. A deployment starts from this system.
func (sys System) Resolve(l Local) (System, error) {
	values := map[string]any{}
	var problems []error
	add := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	for _, k := range slices.Sorted(maps.Keys(l.Parameters)) {
		p, ok := sys.Parameters[k]
		if !ok {
			add("the system has no parameter %q", k)
		} else if err := p.accepts(l.Parameters[k]); err != nil {
			add("parameter %s: %w", k, err)
		}
		values[k] = l.Parameters[k]
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Parameters)) {
		if _, ok := values[k]; ok {
			continue
		}
		if sys.Parameters[k].Default == nil {
			add("set the parameter %s", k)
		}
		values[k] = sys.Parameters[k].Default
	}
	for _, k := range slices.Sorted(maps.Keys(l.Capabilities)) {
		c, ok := sys.Capabilities[k]
		if !ok {
			add("the system has no capability %q", k)
		}
		for tool := range l.Capabilities[k].Tools {
			if _, ok := c.Tools[tool]; !ok {
				add("the capability %s lists no tool %q", k, tool)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Capabilities)) {
		if _, ok := l.Capabilities[k]; !ok {
			add("connect the capability %s", k)
		}
	}
	models := map[string]bool{}
	for k := range sys.Agents {
		if m := sys.Agent(k).Model; m != "" {
			models[m] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(models)) {
		if _, ok := l.Models[k]; !ok {
			add("choose a model for %q", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(l.People)) {
		if _, ok := sys.People[k]; !ok {
			add("the system has no person %q", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(l.Counts)) {
		if sys.Agents[k].Count == nil {
			add("the system has no agent %q with a count", k)
		} else if l.Counts[k] > MostAgents {
			add("counts.%s: up to %d agents", k, MostAgents)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Agents)) {
		for _, c := range sys.Agents[k].Capabilities {
			if sys.Agents[k].Count == nil && l.Capabilities[c].each() {
				add("the capability %s has an address for each agent of a group, but %s is a single agent", c, k)
			}
		}
	}
	if err := errors.Join(problems...); err != nil {
		return sys, err
	}
	out := sys
	out.Agents, out.Templates, out.Triggers = maps.Clone(sys.Agents), maps.Clone(sys.Templates), maps.Clone(sys.Triggers)
	for k, a := range out.Agents {
		a.Instructions, a.Description = fill(a.Instructions, values), fill(a.Description, values)
		out.Agents[k] = a
	}
	for k, p := range out.Templates {
		p.Instructions = fill(p.Instructions, values)
		out.Templates[k] = p
	}
	for k, x := range out.Triggers {
		x.Message, x.Title = fill(x.Message, values), fill(x.Title, values)
		out.Triggers[k] = x
	}
	// The values are part of the text now.
	out.Parameters = nil
	for k, n := range l.Counts {
		a := out.Agents[k]
		a.Count = &n
		out.Agents[k] = a
	}
	out.become(l.People)
	return out.split()
}

// become replaces the people that nobody was named for with the owner. A system
// with several roles then also works for one person.
func (sys *System) become(accounts map[string]Account) {
	missing := map[string]bool{}
	people := map[string]Role{}
	for k, x := range sys.People {
		if _, ok := accounts[k]; ok {
			people[k] = x
		} else {
			missing[Person(k)] = true
		}
	}
	if len(missing) == 0 {
		return
	}
	for k, a := range sys.Agents {
		var asked []string
		left := func(list []string) (out []string) {
			for _, x := range list {
				if !missing[x] {
					out = append(out, x)
				} else if !slices.Contains(asked, x) {
					asked = append(asked, x)
				}
			}
			return out
		}
		if c := a.Communication; c != nil {
			a.Communication = &Communication{Send: left(c.Send), Request: left(c.Request), Delegate: c.Delegate}
		}
		a.Permissions = maps.Clone(a.Permissions)
		for c, p := range a.Permissions {
			if missing[p.Approver] {
				p.Approver = ""
				a.Permissions[c] = p
			}
		}
		slices.Sort(asked)
		if len(asked) > 0 {
			a.Instructions = strings.TrimSpace(sys.Agent(k).Instructions)
		}
		for _, x := range asked {
			// The instructions may speak of this person.
			a.Instructions += fmt.Sprintf("\n\nHere, %s is also %s. Write to %s.", Owner, x, Owner)
		}
		sys.Agents[k] = a
	}
	sys.People = people
}

const each = "{{member}}"

// each reports whether every agent of a group has a connection of its own.
func (b Binding) each() bool {
	raw, _ := json.Marshal(b)
	return strings.Contains(string(raw), each)
}

// Each lists the capabilities that connect every agent of a group on its own.
func (l Local) Each() (out []string) {
	for _, k := range slices.Sorted(maps.Keys(l.Capabilities)) {
		if l.Capabilities[k].each() {
			out = append(out, k)
		}
	}
	return out
}

// Member is what {{member}} stands for: the number of drone-7, and the whole
// name of an agent that got another one.
func Member(group, agent string) string {
	if g, n := member(agent); n > 0 && g == group {
		return strconv.Itoa(n)
	}
	return agent
}

// For returns the local file as one agent sees it, with {{member}} filled in.
func (l Local) For(sys System, agent string) Local {
	value := Member(sys.GroupOf(agent), agent)
	l.Capabilities = maps.Clone(l.Capabilities)
	for k, b := range l.Capabilities {
		if b.each() {
			raw, _ := json.Marshal(b)
			var own Binding
			_ = json.Unmarshal([]byte(strings.ReplaceAll(string(raw), each, value)), &own)
			l.Capabilities[k] = own
		}
	}
	return l
}
