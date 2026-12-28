package agentsystem

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Quality says how to test a system and how the system may change. Agents never
// receive it as instructions.
type Quality struct {
	APIVersion  string                `json:"apiVersion" yaml:"apiVersion" enum:"agent-system-spec/v1alpha1"`
	Kind        string                `json:"kind" yaml:"kind" enum:"Quality"`
	Scenarios   map[string]Scenario   `json:"scenarios" yaml:"scenarios"`
	Evaluations map[string]Evaluation `json:"evaluations,omitempty" yaml:"evaluations,omitempty"`
	Changes     *Changes              `json:"changes,omitempty" yaml:"changes,omitempty"`
	Extensions  Extensions            `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// Scenario is a made-up situation and what must happen in it.
type Scenario struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Covers names the rules of SPEC.md that a conformance test checks.
	Covers []string `json:"covers,omitempty" yaml:"covers,omitempty"`
	Steps  []Step   `json:"steps" yaml:"steps"`
	// Tools gives the answers of tools, by capability and tool.
	Tools map[string]map[string][]Answer `json:"tools,omitempty" yaml:"tools,omitempty"`
	// Script replaces the model with fixed decisions.
	Script []Line  `json:"script,omitempty" yaml:"script,omitempty"`
	Expect []Check `json:"expect" yaml:"expect"`
	// Within is how long the whole scenario may take, such as 90s.
	Within string `json:"within,omitempty" yaml:"within,omitempty"`
}

// Step is one thing that happens to the system. Set exactly one field.
type Step struct {
	Send    *Message  `json:"send,omitempty" yaml:"send,omitempty"`
	Trigger string    `json:"trigger,omitempty" yaml:"trigger,omitempty"`
	Event   *NewEvent `json:"event,omitempty" yaml:"event,omitempty"`
	Stop    string    `json:"stop,omitempty" yaml:"stop,omitempty"`
	Start   string    `json:"start,omitempty" yaml:"start,omitempty"`
	// Restart stops the whole runtime at once and starts it again.
	Restart bool `json:"restart,omitempty" yaml:"restart,omitempty"`
	// Miss names a schedule. The runtime is off while its time passes.
	Miss string `json:"miss,omitempty" yaml:"miss,omitempty"`
	// Remove takes an agent out of the running system.
	Remove string `json:"remove,omitempty" yaml:"remove,omitempty"`
	// Approve and Reject decide a tool call that waits for the owner.
	Approve string `json:"approve,omitempty" yaml:"approve,omitempty"`
	Reject  string `json:"reject,omitempty" yaml:"reject,omitempty"`
	// Answer replies to the open question of an agent.
	Answer *Message `json:"answer,omitempty" yaml:"answer,omitempty"`
	// Await goes on once the check holds.
	Await *Check `json:"await,omitempty" yaml:"await,omitempty"`

	// As is the person who does it, for answer, approve and reject. It is the
	// owner by default, and comes next to the one field.
	As string `json:"as,omitempty" yaml:"as,omitempty" pattern:"person"`
	// In is the conversation of the call for approve and reject.
	In string `json:"in,omitempty" yaml:"in,omitempty" pattern:"conversation"`
	// Refused says that the runtime must not let this person do it.
	Refused bool `json:"refused,omitempty" yaml:"refused,omitempty"`
}
type Message struct {
	To      string `json:"to" yaml:"to"`
	Message string `json:"message" yaml:"message"`
	// Conversation is where somebody writes, such as customer=42. Without it,
	// the owner writes in the main conversation of the agent.
	Conversation string `json:"conversation,omitempty" yaml:"conversation,omitempty" pattern:"conversation"`
}
type NewEvent struct {
	Capability string         `json:"capability" yaml:"capability"`
	Name       string         `json:"name" yaml:"name"`
	Payload    map[string]any `json:"payload,omitempty" yaml:"payload,omitempty"`
	// Agent is the one whose own connection this comes from, for a capability
	// with a connection for each agent of a group.
	Agent string `json:"agent,omitempty" yaml:"agent,omitempty"`
}

// Answer is what a tool returns. The first one that fits the input is used.
type Answer struct {
	When map[string]any `json:"when,omitempty" yaml:"when,omitempty"`
	// After names a tool of the same capability that must have worked before.
	After   string `json:"after,omitempty" yaml:"after,omitempty"`
	Returns any    `json:"returns,omitempty" yaml:"returns,omitempty"`
	Fails   string `json:"fails,omitempty" yaml:"fails,omitempty"`
	// From returns the input of the last call of another tool that worked and had
	// the same values. So a test can read what an agent wrote before.
	From string `json:"from,omitempty" yaml:"from,omitempty"`
	// Times limits how often it is used. Zero means always.
	Times int `json:"times,omitempty" yaml:"times,omitempty"`
	// Takes is how long the tool works before it answers, such as 5s.
	Takes string `json:"takes,omitempty" yaml:"takes,omitempty"`
}

// Line is a fixed decision: once the agent sees this text, it does this.
type Line struct {
	Agent string   `json:"agent" yaml:"agent"`
	When  string   `json:"when" yaml:"when"`
	Do    []Action `json:"do" yaml:"do"`
	// Repeat does it again each time the text arrives in a new message.
	Repeat bool `json:"repeat,omitempty" yaml:"repeat,omitempty"`
	// First goes before everything that the agent still has to do.
	First bool `json:"first,omitempty" yaml:"first,omitempty"`
}

// Action is one thing that an agent does. Set exactly one field.
type Action struct {
	Send     *Outgoing `json:"send,omitempty" yaml:"send,omitempty"`
	Request  *Outgoing `json:"request,omitempty" yaml:"request,omitempty"`
	Delegate *Outgoing `json:"delegate,omitempty" yaml:"delegate,omitempty"`
	Reply    *Reply    `json:"reply,omitempty" yaml:"reply,omitempty"`
	Call     *Call     `json:"call,omitempty" yaml:"call,omitempty"`
	// Cancel withdraws the delegated work with this title.
	Cancel string `json:"cancel,omitempty" yaml:"cancel,omitempty"`
	// Add makes a new agent, and Drop removes one.
	Add  *Hire  `json:"add,omitempty" yaml:"add,omitempty"`
	Drop string `json:"drop,omitempty" yaml:"drop,omitempty"`
	// AsOwner tries to answer what another agent asked the owner. No runtime
	// may let it.
	AsOwner *Message `json:"as_owner,omitempty" yaml:"as_owner,omitempty"`
}
type Outgoing struct {
	To      string `json:"to" yaml:"to"`
	Message string `json:"message" yaml:"message"`
	Title   string `json:"title,omitempty" yaml:"title,omitempty"`
	Urgent  bool   `json:"urgent,omitempty" yaml:"urgent,omitempty"`
	Expires string `json:"expires,omitempty" yaml:"expires,omitempty" pattern:"duration"`
}

// Hire is a new agent: one more of a group, or one with instructions of its
// own and capabilities of the agent that adds it.
type Hire struct {
	Agent        string   `json:"agent,omitempty" yaml:"agent,omitempty"`
	Name         string   `json:"name" yaml:"name" pattern:"key"`
	About        string   `json:"about,omitempty" yaml:"about,omitempty"`
	Instructions string   `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	Capabilities []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
}

// Reply answers the message that holds the text in to, or else the message
// that the line reacts to.
type Reply struct {
	To      string         `json:"to,omitempty" yaml:"to,omitempty"`
	Message string         `json:"message" yaml:"message"`
	Data    map[string]any `json:"data,omitempty" yaml:"data,omitempty"`
	Failed  bool           `json:"failed,omitempty" yaml:"failed,omitempty"`
}
type Call struct {
	Capability string         `json:"capability" yaml:"capability"`
	Tool       string         `json:"tool" yaml:"tool"`
	Input      map[string]any `json:"input,omitempty" yaml:"input,omitempty"`
}

// Check is one thing that must be true. Set exactly one field.
type Check struct {
	// Received holds when the agent has seen the text.
	Received *Text `json:"received,omitempty" yaml:"received,omitempty"`
	// NotReceived is checked at the end, like not_called.
	NotReceived *Text `json:"not_received,omitempty" yaml:"not_received,omitempty"`
	// Together holds when an agent once had all texts in front of it at the same
	// time. NotTogether is checked at the end: it never had more than one.
	Together    *Texts `json:"together,omitempty" yaml:"together,omitempty"`
	NotTogether *Texts `json:"not_together,omitempty" yaml:"not_together,omitempty"`
	// Answered holds when the person got this text from the agent.
	Answered  *Text      `json:"answered,omitempty" yaml:"answered,omitempty"`
	Asked     *Text      `json:"asked,omitempty" yaml:"asked,omitempty"`
	NotAsked  *Text      `json:"not_asked,omitempty" yaml:"not_asked,omitempty"`
	Called    *ToolCheck `json:"called,omitempty" yaml:"called,omitempty"`
	NotCalled *ToolCheck `json:"not_called,omitempty" yaml:"not_called,omitempty"`
	// Held holds while a call of this tool waits for the owner.
	Held string     `json:"held,omitempty" yaml:"held,omitempty"`
	Work *WorkCheck `json:"work,omitempty" yaml:"work,omitempty"`
}
type Text struct {
	// Agent may be left out with asked and answered. Then any agent will do, and
	// also the runtime itself. A group stands for any of its agents.
	Agent    string `json:"agent,omitempty" yaml:"agent,omitempty"`
	Contains string `json:"contains" yaml:"contains"`
	// After is text that the agent must have received before. Only with received.
	After string `json:"after,omitempty" yaml:"after,omitempty"`
	// Person is who was told or asked. Anybody will do without it.
	Person string `json:"person,omitempty" yaml:"person,omitempty" pattern:"person"`
	// Conversation is where somebody was told or asked.
	Conversation string `json:"conversation,omitempty" yaml:"conversation,omitempty" pattern:"conversation"`
	// Times is how often the text may be in front of an agent. Only with received.
	Times int `json:"times,omitempty" yaml:"times,omitempty"`
}
type Texts struct {
	Agent string   `json:"agent" yaml:"agent"`
	Texts []string `json:"texts" yaml:"texts"`
}
type ToolCheck struct {
	Capability string         `json:"capability" yaml:"capability"`
	Tool       string         `json:"tool" yaml:"tool"`
	With       map[string]any `json:"with,omitempty" yaml:"with,omitempty"`
	// Contains is text anywhere in the input, for values that a model words.
	Contains string `json:"contains,omitempty" yaml:"contains,omitempty"`
	// Agent is the one whose own connection was used, for a capability with a
	// connection for each agent of a group.
	Agent string `json:"agent,omitempty" yaml:"agent,omitempty"`
	// Before names a tool of the same capability that was called only later.
	Before string `json:"before,omitempty" yaml:"before,omitempty"`
	// Times is the exact number of calls. Zero means at least one.
	Times int `json:"times,omitempty" yaml:"times,omitempty"`
}
type WorkCheck struct {
	Agent  string         `json:"agent" yaml:"agent"`
	Title  string         `json:"title,omitempty" yaml:"title,omitempty"`
	Status string         `json:"status" yaml:"status" enum:"open,working,waiting,done,failed,cancelled"`
	Data   map[string]any `json:"data,omitempty" yaml:"data,omitempty"`
	// Times is the exact number of pieces of work with this title, whatever
	// their status. Zero means at least one.
	Times int `json:"times,omitempty" yaml:"times,omitempty"`
}

// Evaluation runs scenarios several times and scores the outcome.
type Evaluation struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Scenarios lists names. Without it, all are used.
	Scenarios []string `json:"scenarios,omitempty" yaml:"scenarios,omitempty"`
	// Model runs let the agents decide. Scripted runs follow the script.
	Mode        string `json:"mode" yaml:"mode" enum:"scripted,model"`
	Repetitions int    `json:"repetitions,omitempty" yaml:"repetitions,omitempty"`
	// PassRate is the share of runs of each scenario that must pass.
	PassRate int    `json:"pass_rate,omitempty" yaml:"pass_rate,omitempty" max:"100"`
	Every    string `json:"every,omitempty" yaml:"every,omitempty" enum:"hour,day,week"`
	Judge    *Judge `json:"judge,omitempty" yaml:"judge,omitempty"`
	// CostUSD is the most that one run of the evaluation may use.
	CostUSD float64 `json:"cost_usd,omitempty" yaml:"cost_usd,omitempty"`
}
type Judge struct {
	Model        string `json:"model,omitempty" yaml:"model,omitempty" pattern:"key"`
	Rubric       string `json:"rubric" yaml:"rubric"`
	MinimumScore int    `json:"minimum_score" yaml:"minimum_score" max:"100"`
}

// Changes controls how a running system may change. The system that runs now
// supplies the rules and tests for its successor.
type Changes struct {
	Mode      string   `json:"mode" yaml:"mode" enum:"manual,approval,automatic"`
	Allowed   []string `json:"allowed,omitempty" yaml:"allowed,omitempty" enum:"agents,instructions,models,skills,communication,capabilities,permissions,templates,triggers,budgets,creation,people,parameters,extensions,metadata"`
	Protected []string `json:"protected,omitempty" yaml:"protected,omitempty" enum:"agents,instructions,models,skills,communication,capabilities,permissions,templates,triggers,budgets,creation,people,parameters,extensions,metadata"`
	// Require names evaluations that a new version must pass.
	Require []string `json:"require,omitempty" yaml:"require,omitempty"`
}

// ParseQuality reads the tests of a system and checks every reference.
func (sys System) ParseQuality(data []byte) (Quality, error) {
	var q Quality
	if err := decode(data, &q); err != nil {
		return q, err
	}
	for _, k := range slices.Sorted(maps.Keys(q.Scenarios)) {
		if err := sys.checkScenario(q.Scenarios[k]); err != nil {
			return q, fmt.Errorf("scenarios.%s: %w", k, err)
		}
	}
	for k, e := range q.Evaluations {
		for _, name := range e.Scenarios {
			if _, ok := q.Scenarios[name]; !ok {
				return q, fmt.Errorf("evaluations.%s: unknown scenario %q", k, name)
			}
		}
		if e.Repetitions > 20 {
			return q, fmt.Errorf("evaluations.%s: at most 20 repetitions", k)
		}
		if e.Judge != nil && e.Mode != "model" {
			return q, fmt.Errorf("evaluations.%s: a judge needs model runs", k)
		}
	}
	if c := q.Changes; c != nil {
		for _, k := range c.Allowed {
			if slices.Contains(c.Protected, k) {
				return q, fmt.Errorf("changes: %s is both allowed and protected", k)
			}
		}
		for _, k := range c.Require {
			if _, ok := q.Evaluations[k]; !ok {
				return q, fmt.Errorf("changes: unknown evaluation %q", k)
			}
		}
		if c.Mode == "automatic" && (len(c.Allowed) == 0 || len(c.Require) == 0) {
			return q, errors.New("changes: automatic needs allowed and require")
		}
	}
	return q, nil
}

func (sys System) checkScenario(s Scenario) error {
	if len(s.Steps) == 0 || len(s.Expect) == 0 {
		return errors.New("needs steps and expect")
	}
	if s.Within != "" {
		if d, err := time.ParseDuration(s.Within); err != nil || d <= 0 || d > time.Hour {
			return errors.New("within must be a time up to 1h, such as 90s")
		}
	}
	added := map[string]bool{}
	for _, l := range s.Script {
		for _, a := range l.Do {
			if a.Add != nil {
				added[a.Add.Name] = true
			}
		}
	}
	agent := func(k string) error {
		if !added[k] && (!sys.known(k) || strings.HasPrefix(k, "@")) {
			return fmt.Errorf("unknown agent %q", k)
		}
		return nil
	}
	single := func(k string) error {
		if sys.Agents[k].Count != nil {
			return fmt.Errorf("%s is a group. Name one of its agents, such as %s-1", k, k)
		}
		return agent(k)
	}
	tool := func(capability, name string) error {
		if _, ok := sys.Capabilities[capability].Tools[name]; !ok {
			return fmt.Errorf("unknown tool %s of capability %q", name, capability)
		}
		return nil
	}
	anyTool := func(name string) error {
		for _, c := range sys.Capabilities {
			if _, ok := c.Tools[name]; ok {
				return nil
			}
		}
		return fmt.Errorf("unknown tool %q", name)
	}
	check := func(c Check) error {
		if n := set(c); n != 1 {
			return errors.New("a check has exactly one field")
		}
		for _, x := range []*Text{c.Received, c.NotReceived, c.Answered, c.Asked, c.NotAsked} {
			if x != nil {
				spoken := x == c.Asked || x == c.Answered || x == c.NotAsked
				if (x.After != "" || x.Times > 0) && x != c.Received {
					return errors.New("after and times belong to received")
				}
				if !spoken && (x.Person != "" || x.Conversation != "") {
					return errors.New("person and conversation belong to asked and answered")
				}
				if x.Person != "" && !sys.known(x.Person) {
					return fmt.Errorf("unknown person %q", x.Person)
				}
				if x.Agent == "" && spoken {
					return nil
				}
				return agent(x.Agent)
			}
		}
		for _, x := range []*Texts{c.Together, c.NotTogether} {
			if x != nil {
				if len(x.Texts) < 2 {
					return errors.New("name at least two texts")
				}
				return agent(x.Agent)
			}
		}
		for _, x := range []*ToolCheck{c.Called, c.NotCalled} {
			if x != nil {
				if x.Before != "" {
					if err := tool(x.Capability, x.Before); err != nil {
						return err
					}
				}
				return tool(x.Capability, x.Tool)
			}
		}
		if c.Work != nil {
			return agent(c.Work.Agent)
		}
		return anyTool(c.Held)
	}
	for i, x := range s.Steps {
		var err error
		as, refused, in := x.As, x.Refused, x.In
		x.As, x.Refused, x.In = "", false, ""
		switch {
		case set(x) != 1:
			err = errors.New("a step has exactly one field")
		case (as != "" || refused) && x.Answer == nil && x.Approve == "" && x.Reject == "":
			err = errors.New("as and refused belong to answer, approve and reject")
		case in != "" && x.Approve == "" && x.Reject == "":
			err = errors.New("in belongs to approve and reject")
		case as != "" && !sys.known(as):
			err = fmt.Errorf("unknown person %q", as)
		case x.Send != nil:
			err = single(x.Send.To)
		case x.Answer != nil:
			err = single(x.Answer.To)
		case x.Stop != "" || x.Start != "":
			err = single(x.Stop + x.Start)
		case x.Approve != "" || x.Reject != "":
			err = anyTool(x.Approve + x.Reject)
		case x.Remove != "":
			err = single(x.Remove)
		case x.Trigger != "":
			if _, ok := sys.Triggers[x.Trigger]; !ok {
				err = fmt.Errorf("unknown trigger %q", x.Trigger)
			}
		case x.Miss != "":
			if sys.Triggers[x.Miss].Schedule == nil {
				err = fmt.Errorf("unknown schedule %q", x.Miss)
			}
		case x.Event != nil:
			e, ok := sys.Capabilities[x.Event.Capability].Events[x.Event.Name]
			if !ok {
				err = fmt.Errorf("unknown event %q", x.Event.Name)
			} else {
				err = e.Payload.Accepts(any(x.Event.Payload))
			}
		case x.Await != nil:
			err = check(*x.Await)
			if x.Await.NotCalled != nil || x.Await.NotReceived != nil || x.Await.NotTogether != nil || x.Await.NotAsked != nil {
				err = errors.New("await something that happens")
			}
		}
		if err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
	}
	for capability, tools := range s.Tools {
		for name, answers := range tools {
			if err := tool(capability, name); err != nil {
				return err
			}
			for _, x := range answers {
				n := 0
				for _, on := range []bool{x.Returns != nil, x.Fails != "", x.From != ""} {
					if on {
						n++
					}
				}
				if x.Takes != "" {
					// Without an answer of its own, the tool returns {ok: true}.
					if d, err := time.ParseDuration(x.Takes); err != nil || d <= 0 || d > time.Minute {
						return fmt.Errorf("tools.%s.%s: takes must be a time up to 1m, such as 5s", capability, name)
					}
				}
				if n > 1 || n == 0 && x.Takes == "" {
					return fmt.Errorf("tools.%s.%s: set one of returns, fails and from", capability, name)
				}
				for field, other := range map[string]string{"after": x.After, "from": x.From} {
					if other == "" {
						continue
					}
					if err := tool(capability, other); err != nil {
						return fmt.Errorf("tools.%s.%s: %s: %w", capability, name, field, err)
					}
				}
				if x.Returns != nil {
					if err := sys.Capabilities[capability].Tools[name].Output.Accepts(x.Returns); err != nil {
						return fmt.Errorf("tools.%s.%s: returns: %w", capability, name, err)
					}
				}
			}
		}
	}
	for i, l := range s.Script {
		err := agent(l.Agent)
		if strings.TrimSpace(l.When) == "" || len(l.Do) == 0 {
			err = errors.New("needs when and do")
		}
		for _, a := range l.Do {
			// Who may do what is up to the runtime: a test can try what is forbidden.
			switch {
			case set(a) != 1:
				err = errors.New("an action has exactly one field")
			case a.Call != nil:
				err = errors.Join(err, tool(a.Call.Capability, a.Call.Tool))
			case a.AsOwner != nil:
				err = errors.Join(err, agent(a.AsOwner.To))
			case a.Reply == nil:
				for _, x := range []*Outgoing{a.Send, a.Request, a.Delegate} {
					if x != nil && !added[x.To] && !sys.known(x.To) {
						err = errors.Join(err, fmt.Errorf("unknown address %q", x.To))
					}
				}
			}
		}
		if err != nil {
			return fmt.Errorf("script[%d]: %w", i, err)
		}
	}
	for i, c := range s.Expect {
		if err := check(c); err != nil {
			return fmt.Errorf("expect[%d]: %w", i, err)
		}
	}
	return nil
}

// set counts the fields of a one-of struct that have a value.
func set(v any) int {
	n, r := 0, reflect.ValueOf(v)
	for i := range r.NumField() {
		if !r.Field(i).IsZero() {
			n++
		}
	}
	return n
}
