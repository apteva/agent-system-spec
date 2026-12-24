// Package agentsystem defines a runtime-independent format for systems of agents.
// SPEC.md is the specification. This package reads and checks the documents.
package agentsystem

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Version is the format version. A document names it in apiVersion.
const Version = "agent-system-spec/v1alpha1"

const (
	// KeyPattern applies to every name that a document defines.
	KeyPattern = "^[a-z][a-z0-9_-]{0,63}$"
	// EventPattern applies to event names, such as document.created.
	EventPattern = "^[a-z][a-z0-9_-]*([.][a-z0-9_-]+)*$"
	// VendorPattern applies to extensions, such as com.example.
	VendorPattern = "^[a-z][a-z0-9-]*([.][a-z0-9-]+)+$"
	// SemverPattern applies to the version of a system.
	SemverPattern = `^(0|[1-9]\d*)[.](0|[1-9]\d*)[.](0|[1-9]\d*)(-[0-9A-Za-z.-]+)?$`
)

// Owner is the person the system works for. Every agent may tell or ask the
// owner. No agent can act as the owner.
const Owner = "@owner"

// Extensions hold settings of one runtime, grouped by its reverse domain name.
// Others keep them and may ignore them, unless required_extensions names them.
type Extensions map[string]map[string]any

// Schema is a JSON Schema limited to the keywords listed in SPEC.md.
type Schema map[string]any

type System struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion" enum:"agent-system-spec/v1alpha1"`
	Kind       string `json:"kind" yaml:"kind" enum:"System"`
	Name       string `json:"name" yaml:"name"`

	// Identity of a published system.
	ID          string   `json:"id,omitempty" yaml:"id,omitempty" pattern:"id"`
	Version     string   `json:"version,omitempty" yaml:"version,omitempty" pattern:"semver"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Authors     []Author `json:"authors,omitempty" yaml:"authors,omitempty"`
	License     string   `json:"license,omitempty" yaml:"license,omitempty"`

	Parameters map[string]Parameter `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	Agents     map[string]Agent     `json:"agents" yaml:"agents"`
	// Entry is the agent that people talk to by default.
	Entry        string                `json:"entry,omitempty" yaml:"entry,omitempty"`
	Capabilities map[string]Capability `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	Templates    map[string]Template   `json:"templates,omitempty" yaml:"templates,omitempty"`
	Skills       map[string]Skill      `json:"skills,omitempty" yaml:"skills,omitempty"`
	Triggers     map[string]Trigger    `json:"triggers,omitempty" yaml:"triggers,omitempty"`
	// Budget covers all agents together.
	Budget *Budget `json:"budget,omitempty" yaml:"budget,omitempty"`
	Limits *Limits `json:"limits,omitempty" yaml:"limits,omitempty"`

	Extensions         Extensions `json:"extensions,omitempty" yaml:"extensions,omitempty"`
	RequiredExtensions []string   `json:"required_extensions,omitempty" yaml:"required_extensions,omitempty"`
}
type Author struct {
	Name string `json:"name" yaml:"name"`
	URL  string `json:"url,omitempty" yaml:"url,omitempty"`
}

// Parameter is a value that differs between installations. Text refers to it
// as {{name}}. Without a default the local file must set it.
type Parameter struct {
	Type        string `json:"type" yaml:"type" enum:"string,number,integer,boolean"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Default     any    `json:"default,omitempty" yaml:"default,omitempty"`
	Options     []any  `json:"options,omitempty" yaml:"options,omitempty"`
}

type Agent struct {
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Description tells other agents what this one is for.
	Description  string `json:"description,omitempty" yaml:"description,omitempty"`
	Instructions string `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	Template     string `json:"template,omitempty" yaml:"template,omitempty"`
	// Model is a name that the local file gives a provider and model.
	Model  string   `json:"model,omitempty" yaml:"model,omitempty" pattern:"key"`
	Effort string   `json:"effort,omitempty" yaml:"effort,omitempty" enum:"low,medium,high"`
	Skills []string `json:"skills,omitempty" yaml:"skills,omitempty"`

	Capabilities  []string               `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	Permissions   map[string]Permissions `json:"permissions,omitempty" yaml:"permissions,omitempty"`
	Communication *Communication         `json:"communication,omitempty" yaml:"communication,omitempty"`
	// Result is the data that finished work of this agent must carry.
	Result     Schema     `json:"result,omitempty" yaml:"result,omitempty"`
	Budget     *Budget    `json:"budget,omitempty" yaml:"budget,omitempty"`
	Creation   *Creation  `json:"creation,omitempty" yaml:"creation,omitempty"`
	Extensions Extensions `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// Template shares behavior between agents. It never grants access.
type Template struct {
	Description  string     `json:"description,omitempty" yaml:"description,omitempty"`
	Instructions string     `json:"instructions" yaml:"instructions"`
	Model        string     `json:"model,omitempty" yaml:"model,omitempty" pattern:"key"`
	Effort       string     `json:"effort,omitempty" yaml:"effort,omitempty" enum:"low,medium,high"`
	Skills       []string   `json:"skills,omitempty" yaml:"skills,omitempty"`
	Result       Schema     `json:"result,omitempty" yaml:"result,omitempty"`
	Extensions   Extensions `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// Communication lists who this agent may contact. Nobody by default.
type Communication struct {
	Send     []string `json:"send,omitempty" yaml:"send,omitempty"`
	Request  []string `json:"request,omitempty" yaml:"request,omitempty"`
	Delegate []string `json:"delegate,omitempty" yaml:"delegate,omitempty"`
}

// Capability is something the system needs from outside, such as a file store.
// With tools, an agent gets exactly these. Without, it gets whatever the local
// file connects, and nothing can be checked beforehand.
type Capability struct {
	Description string           `json:"description,omitempty" yaml:"description,omitempty"`
	Tools       map[string]Tool  `json:"tools,omitempty" yaml:"tools,omitempty"`
	Events      map[string]Event `json:"events,omitempty" yaml:"events,omitempty" keys:"event"`
	Extensions  Extensions       `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}
type Tool struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Input       Schema `json:"input,omitempty" yaml:"input,omitempty"`
	Output      Schema `json:"output,omitempty" yaml:"output,omitempty"`
	// ReadOnly tools change nothing. A default of ask lets them through.
	ReadOnly bool `json:"read_only,omitempty" yaml:"read_only,omitempty"`
}
type Event struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Payload     Schema `json:"payload,omitempty" yaml:"payload,omitempty"`
}

// Permissions narrow one capability for one agent. Deny wins over ask, and ask
// wins over allow.
type Permissions struct {
	Default string   `json:"default,omitempty" yaml:"default,omitempty" enum:"allow,ask,deny"`
	Allow   []string `json:"allow,omitempty" yaml:"allow,omitempty"`
	Ask     []string `json:"ask,omitempty" yaml:"ask,omitempty"`
	Deny    []string `json:"deny,omitempty" yaml:"deny,omitempty"`
}

// Skill points to an Agent Skills folder: a path next to the agent system file or an
// HTTPS address. The folder holds SKILL.md.
type Skill struct {
	Source      string `json:"source" yaml:"source"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Budget limits usage per period in UTC. Reaching it holds new work and asks
// the owner.
type Budget struct {
	CostUSD float64 `json:"cost_usd,omitempty" yaml:"cost_usd,omitempty"`
	Tokens  int     `json:"tokens,omitempty" yaml:"tokens,omitempty"`
	Period  string  `json:"period" yaml:"period" enum:"day,month"`
}

// Creation lets an agent add agents to the system.
type Creation struct {
	Templates []string `json:"templates,omitempty" yaml:"templates,omitempty"`
	// AnyInstructions also allows agents that follow no template.
	AnyInstructions bool `json:"any_instructions,omitempty" yaml:"any_instructions,omitempty"`
	Max             int  `json:"max" yaml:"max"`
}
type Limits struct {
	Agents int `json:"agents,omitempty" yaml:"agents,omitempty"`
	// Depth is how many generations of created agents may exist.
	Depth int `json:"depth,omitempty" yaml:"depth,omitempty"`
}

// Trigger sends an agent a message at set times or when an event happens.
type Trigger struct {
	Agent    string        `json:"agent" yaml:"agent"`
	Schedule *Schedule     `json:"schedule,omitempty" yaml:"schedule,omitempty"`
	Event    *EventTrigger `json:"event,omitempty" yaml:"event,omitempty"`
	Message  string        `json:"message,omitempty" yaml:"message,omitempty"`
	// Title makes each run a work item.
	Title  string `json:"title,omitempty" yaml:"title,omitempty"`
	Paused bool   `json:"paused,omitempty" yaml:"paused,omitempty"`
}
type EventTrigger struct {
	Capability string         `json:"capability" yaml:"capability"`
	Names      []string       `json:"names" yaml:"names"`
	Match      map[string]any `json:"match,omitempty" yaml:"match,omitempty"`
}

var patterns = map[string]*regexp.Regexp{
	"key": regexp.MustCompile(KeyPattern), "event": regexp.MustCompile(EventPattern), "vendor": regexp.MustCompile(VendorPattern),
	"id": regexp.MustCompile(VendorPattern), "semver": regexp.MustCompile(SemverPattern),
}

// Parse reads a system in YAML or JSON and checks it completely.
func Parse(data []byte) (System, error) {
	var sys System
	if err := decode(data, &sys); err != nil {
		return sys, err
	}
	return sys, sys.check()
}

// Agent returns one agent with the behavior of its template filled in.
func (sys System) Agent(key string) Agent {
	a := sys.Agents[key]
	if a.Name == "" {
		a.Name = key
	}
	p, ok := sys.Templates[a.Template]
	if !ok {
		return a
	}
	if a.Description == "" {
		a.Description = p.Description
	}
	if a.Instructions == "" {
		a.Instructions = p.Instructions
	}
	if a.Model == "" {
		a.Model = p.Model
	}
	if a.Effort == "" {
		a.Effort = p.Effort
	}
	if a.Skills == nil {
		a.Skills = p.Skills
	}
	if a.Result == nil {
		a.Result = p.Result
	}
	if len(p.Extensions) > 0 {
		x := maps.Clone(p.Extensions)
		maps.Copy(x, a.Extensions)
		a.Extensions = x
	}
	return a
}

// MayContact reports whether an agent may start a send, request or delegate.
// An answer to a message never needs permission.
func (sys System) MayContact(from, action, to string) bool {
	a, ok := sys.Agents[from]
	if !ok || from == to {
		return false
	}
	if to == Owner {
		return action == "send" || action == "request"
	}
	if _, ok := sys.Agents[to]; !ok || a.Communication == nil {
		return false
	}
	switch action {
	case "send":
		return slices.Contains(a.Communication.Send, to)
	case "request":
		return slices.Contains(a.Communication.Request, to)
	case "delegate":
		return slices.Contains(a.Communication.Delegate, to)
	}
	return false
}

// Effect decides one tool call: allow, ask or deny.
func (sys System) Effect(agent, capability, tool string) string {
	a := sys.Agents[agent]
	c := sys.Capabilities[capability]
	if !slices.Contains(a.Capabilities, capability) {
		return "deny"
	}
	contract, known := c.Tools[tool]
	if len(c.Tools) > 0 && !known {
		return "deny"
	}
	p := a.Permissions[capability]
	switch {
	case slices.Contains(p.Deny, tool):
		return "deny"
	case slices.Contains(p.Ask, tool):
		return "ask"
	case slices.Contains(p.Allow, tool):
		return "allow"
	case p.Default == "ask" && contract.ReadOnly, p.Default == "":
		return "allow"
	}
	return p.Default
}

func (sys System) check() error {
	if len(sys.Agents) == 0 {
		return errors.New("a system needs at least one agent")
	}
	if sys.Limits != nil && sys.Limits.Agents > 0 && len(sys.Agents) > sys.Limits.Agents {
		return errors.New("limits.agents: the system already has more agents")
	}
	agents := func(path string, keys ...string) error {
		for _, k := range keys {
			if _, ok := sys.Agents[k]; !ok {
				return fmt.Errorf("%s: unknown agent %q", path, k)
			}
		}
		return nil
	}
	if sys.Entry != "" {
		if err := agents("entry", sys.Entry); err != nil {
			return err
		}
	}
	for k, p := range sys.Parameters {
		if err := p.check(); err != nil {
			return fmt.Errorf("parameters.%s: %w", k, err)
		}
	}
	if err := sys.Budget.check(); err != nil {
		return fmt.Errorf("budget: %w", err)
	}
	for _, k := range sys.RequiredExtensions {
		if !patterns["vendor"].MatchString(k) {
			return fmt.Errorf("required_extensions: invalid name %q", k)
		}
	}
	for k, c := range sys.Capabilities {
		for name, x := range c.Tools {
			for field, s := range map[string]Schema{"input": x.Input, "output": x.Output} {
				if err := s.check(field == "input"); err != nil {
					return fmt.Errorf("capabilities.%s.tools.%s.%s: %w", k, name, field, err)
				}
			}
		}
		for name, x := range c.Events {
			if err := x.Payload.check(true); err != nil {
				return fmt.Errorf("capabilities.%s.events.%s: %w", k, name, err)
			}
		}
	}
	for k, x := range sys.Skills {
		if !validSource(x.Source) {
			return fmt.Errorf("skills.%s: use a path inside the system's folder or an https address", k)
		}
	}
	skills := func(path string, keys []string) error {
		for _, k := range keys {
			if _, ok := sys.Skills[k]; !ok {
				return fmt.Errorf("%s: unknown skill %q", path, k)
			}
		}
		return nil
	}
	for k, p := range sys.Templates {
		if err := errors.Join(skills("templates."+k, p.Skills), p.Result.check(true), sys.placeholders(p.Instructions)); err != nil {
			return fmt.Errorf("templates.%s: %w", k, err)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Agents)) {
		if err := sys.checkAgent(sys.Agents[k], agents, skills); err != nil {
			return fmt.Errorf("agents.%s: %w", k, err)
		}
	}
	for k, x := range sys.Triggers {
		if err := errors.Join(agents("agent", x.Agent), sys.checkTrigger(x)); err != nil {
			return fmt.Errorf("triggers.%s: %w", k, err)
		}
	}
	return nil
}

func (sys System) checkAgent(a Agent, agents func(string, ...string) error, skills func(string, []string) error) error {
	if a.Template != "" {
		if _, ok := sys.Templates[a.Template]; !ok {
			return fmt.Errorf("unknown template %q", a.Template)
		}
	} else if a.Instructions == "" {
		return errors.New("needs instructions or a template")
	}
	for _, k := range a.Capabilities {
		if _, ok := sys.Capabilities[k]; !ok {
			return fmt.Errorf("unknown capability %q", k)
		}
	}
	for k, p := range a.Permissions {
		if !slices.Contains(a.Capabilities, k) {
			return fmt.Errorf("permissions.%s: the agent does not have this capability", k)
		}
		tools := sys.Capabilities[k].Tools
		seen := map[string]bool{}
		for _, name := range slices.Concat(p.Allow, p.Ask, p.Deny) {
			if _, ok := tools[name]; !ok {
				return fmt.Errorf("permissions.%s: the capability lists no tool %q", k, name)
			}
			if seen[name] {
				return fmt.Errorf("permissions.%s: %q has two rules", k, name)
			}
			seen[name] = true
		}
	}
	if c := a.Communication; c != nil {
		if err := agents("communication", slices.Concat(c.Send, c.Request, c.Delegate)...); err != nil {
			return err
		}
	}
	if c := a.Creation; c != nil {
		if c.Max < 1 || len(c.Templates) == 0 && !c.AnyInstructions {
			return errors.New("creation: needs max and templates or any_instructions")
		}
		for _, k := range c.Templates {
			if _, ok := sys.Templates[k]; !ok {
				return fmt.Errorf("creation: unknown template %q", k)
			}
		}
	}
	return errors.Join(skills("skills", a.Skills), a.Budget.check(), a.Result.check(true), sys.placeholders(a.Instructions, a.Description))
}

func (sys System) checkTrigger(x Trigger) error {
	if (x.Schedule == nil) == (x.Event == nil) {
		return errors.New("set either schedule or event")
	}
	if len(x.Message) > 8192 || len(x.Title) > 200 {
		return errors.New("a message has up to 8192 characters and a title up to 200")
	}
	if x.Schedule != nil {
		if x.Message == "" {
			return errors.New("a schedule needs a message")
		}
		return errors.Join(x.Schedule.Validate(), sys.placeholders(x.Message, x.Title))
	}
	c, ok := sys.Capabilities[x.Event.Capability]
	if !ok {
		return fmt.Errorf("unknown capability %q", x.Event.Capability)
	}
	if len(x.Event.Names) == 0 {
		return errors.New("name at least one event")
	}
	for _, name := range x.Event.Names {
		if _, ok := c.Events[name]; !ok {
			return fmt.Errorf("capability %s lists no event %q", x.Event.Capability, name)
		}
	}
	return sys.placeholders(x.Message, x.Title)
}

func (b *Budget) check() error {
	if b != nil && b.CostUSD <= 0 && b.Tokens <= 0 {
		return errors.New("a budget needs cost_usd or tokens")
	}
	return nil
}

func validSource(s string) bool {
	if rest, ok := strings.CutPrefix(s, "https://"); ok {
		return rest != "" && !strings.ContainsAny(rest, "@ ")
	}
	if strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\:") {
		return false
	}
	return !slices.Contains(strings.Split(s, "/"), "..")
}
