package agentsystem

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Group is an entry that stands for several agents.
type Group struct {
	// Agent is what every agent of the group is.
	Agent Agent
	// Members lists their names in the order in which they were added.
	Members []string
}

var numbered = regexp.MustCompile(`^(.+)-([1-9][0-9]*)$`)

// member splits a name such as drone-7. The number is 0 for other names.
func member(name string) (group string, n int) {
	m := numbered.FindStringSubmatch(name)
	if m == nil {
		return "", 0
	}
	n, _ = strconv.Atoi(m[2])
	return m[1], n
}

// size is the number of agents at the start.
func (sys System) size() int {
	n := 0
	for _, a := range sys.Agents {
		if a.Count == nil {
			n++
		} else {
			n += *a.Count
		}
	}
	return n
}

// GroupOf is the group that an agent belongs to, or nothing.
func (sys System) GroupOf(agent string) string {
	for k, g := range sys.Groups {
		if slices.Contains(g.Members, agent) {
			return k
		}
	}
	return ""
}

// split moves the entries with a count to Groups and adds their agents.
func (sys System) split() (System, error) {
	groups := map[string]Group{}
	for k, a := range sys.Agents {
		if a.Count != nil {
			groups[k] = Group{Agent: a}
		}
	}
	sys.Agents, sys.Groups = maps.Clone(sys.Agents), groups
	for _, k := range slices.Sorted(maps.Keys(groups)) {
		delete(sys.Agents, k)
	}
	for _, k := range slices.Sorted(maps.Keys(groups)) {
		for i := range *groups[k].Agent.Count {
			var err error
			if sys, err = sys.Add(k, fmt.Sprintf("%s-%d", k, i+1), ""); err != nil {
				return sys, err
			}
		}
	}
	return sys, nil
}

// Add returns the system with one more agent in a group. Whoever adds it only
// chooses its name and what it is about, such as "Client: Acme".
func (sys System) Add(group, name, about string) (System, error) {
	g, ok := sys.Groups[group]
	if !ok {
		return sys, fmt.Errorf("unknown group %q", group)
	}
	a := g.Agent
	a.Count = nil
	told := fmt.Sprintf("You are %s, one of the agents called %s.", name, group)
	if about = strings.TrimSpace(about); about != "" {
		told += " " + about
	}
	if a.Template != "" && a.Instructions == "" {
		a.Instructions = sys.Templates[a.Template].Instructions
	}
	a.Name, a.Instructions = name, strings.TrimSpace(a.Instructions)+"\n\n"+told
	out, err := sys.Put(name, a)
	if err != nil {
		return sys, err
	}
	out.Groups = maps.Clone(sys.Groups)
	out.Groups[group] = Group{g.Agent, append(slices.Clone(g.Members), name)}
	return out, nil
}

// Put returns the system with an agent under a new name.
func (sys System) Put(name string, a Agent) (System, error) {
	if !patterns["key"].MatchString(name) {
		return sys, fmt.Errorf("%q cannot be a name. Use up to 64 lowercase letters, digits, - and _, and start with a letter", name)
	}
	if _, ok := sys.Agents[name]; ok || sys.Groups[name].Members != nil || sys.Groups[name].Agent.Count != nil {
		return sys, fmt.Errorf("the name %s is taken", name)
	}
	if sys.Limits != nil && sys.Limits.Agents > 0 && len(sys.Agents) >= sys.Limits.Agents {
		return sys, fmt.Errorf("the system may have %d agents and has them", sys.Limits.Agents)
	}
	sys.Agents = maps.Clone(sys.Agents)
	sys.Agents[name] = a
	return sys, nil
}

// Invent returns the system with an agent that has a new role. It gets nothing
// that the agent by does not have, with the same permissions, and only the two
// of them can write to each other.
func (sys System) Invent(by, name, instructions string, capabilities []string) (System, error) {
	maker := sys.Agent(by)
	if strings.TrimSpace(instructions) == "" {
		return sys, errors.New("say what the new agent is for")
	}
	a := Agent{Instructions: instructions, Model: maker.Model, Effort: maker.Effort, Capabilities: slices.Clone(capabilities), Permissions: map[string]Permissions{},
		Communication: &Communication{Send: []string{by}, Request: []string{by}}}
	for _, k := range capabilities {
		if !slices.Contains(maker.Capabilities, k) {
			return sys, fmt.Errorf("you do not have %q yourself, so you cannot give it to anybody", k)
		}
		if p, ok := maker.Permissions[k]; ok {
			a.Permissions[k] = p
		}
	}
	out, err := sys.Put(name, a)
	if err != nil {
		return sys, err
	}
	var c Communication
	if maker.Communication != nil {
		c = *maker.Communication
	}
	own := out.Agents[by]
	own.Communication = &Communication{Send: append(slices.Clone(c.Send), name), Request: append(slices.Clone(c.Request), name), Delegate: append(slices.Clone(c.Delegate), name)}
	out.Agents[by] = own
	return out, nil
}

// Without returns the system without one agent. Nobody can contact it any more.
func (sys System) Without(agent string) System {
	left := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(k string) bool { return k == agent })
	}
	sys.Agents, sys.Triggers, sys.Groups = maps.Clone(sys.Agents), maps.Clone(sys.Triggers), maps.Clone(sys.Groups)
	delete(sys.Agents, agent)
	for k, a := range sys.Agents {
		if c := a.Communication; c != nil {
			a.Communication = &Communication{Send: left(c.Send), Request: left(c.Request), Delegate: left(c.Delegate)}
			sys.Agents[k] = a
		}
	}
	for k, g := range sys.Groups {
		sys.Groups[k] = Group{g.Agent, left(g.Members)}
	}
	maps.DeleteFunc(sys.Triggers, func(_ string, t Trigger) bool { return t.Agent == agent })
	if sys.Entry == agent {
		sys.Entry = ""
	}
	return sys
}

// names checks that every event of a kind has the field that a conversation needs.
func (e Event) names(field string) error {
	if field == "" {
		return nil
	}
	fields, _ := e.Payload["properties"].(map[string]any)
	x, _ := fields[field].(map[string]any)
	switch x["type"] {
	case "string", "integer":
		return nil
	case nil:
		return fmt.Errorf("lists no field %q in its payload", field)
	}
	return fmt.Errorf("needs text or a whole number in %q", field)
}

// Conversation returns the name of the conversation that an event belongs to,
// such as customer=42. The same field with the same value is the same one,
// whatever trigger it came from.
func Conversation(field string, payload map[string]any) (string, error) {
	if field == "" {
		return "", nil
	}
	value := ""
	switch x := payload[field].(type) {
	case string:
		value = strings.TrimSpace(x)
	case int:
		value = strconv.Itoa(x)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			value = strconv.FormatInt(int64(x), 10)
		}
	case json.Number:
		value = x.String()
	}
	if value == "" || len(value) > 200 || strings.ContainsFunc(value, func(r rune) bool { return r < ' ' }) {
		return "", fmt.Errorf("the event does not say which %s it belongs to", field)
	}
	return field + "=" + value, nil
}

// Duration reads a length of time, such as 90s, 2h or 3d.
func Duration(s string) (time.Duration, error) {
	if !patterns["duration"].MatchString(s) {
		return 0, errors.New("use a length of time such as 90s, 30m, 2h or 3d")
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		return time.Duration(n) * 24 * time.Hour, err
	}
	return time.ParseDuration(s)
}
