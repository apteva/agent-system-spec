package bridge

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	spec "github.com/apteva/agent-system-spec"
)

type obj = map[string]any

var actions = map[string]string{"send_message": Send, "ask": Request, "hand_over": Delegate}

// contacts lists whom an agent can reach with a kind of message: people, agents
// and groups. It can also reach each agent of a group by its name.
func (b *Bridge) contacts(agent, kind string) []string {
	out := []string{spec.Owner}
	for _, k := range slices.Sorted(maps.Keys(b.system.People)) {
		out = append(out, spec.Person(k))
	}
	for _, k := range slices.Sorted(maps.Keys(b.system.Agents)) {
		if g := b.system.GroupOf(k); g == "" || !b.system.MayContact(agent, kind, g) {
			out = append(out, k)
		}
	}
	out = slices.Concat(out, slices.Sorted(maps.Keys(b.system.Groups)))
	return slices.DeleteFunc(out, func(k string) bool { return !b.system.MayContact(agent, kind, k) })
}

// who describes the contacts of an agent.
func (b *Bridge) who(to []string, kind string) string {
	var out []string
	for _, k := range to {
		about := b.system.Agent(k).Description
		if strings.HasPrefix(k, "@") {
			about = b.system.People[k[1:]].Description
		}
		if g, ok := b.system.Groups[k]; ok {
			reach := "one of these agents, the one with the least open work"
			if kind == Send {
				reach = "all of these agents"
			}
			names := strings.Join(g.Members[:min(len(g.Members), 30)], ", ")
			if len(g.Members) > 30 {
				names += " and so on to " + g.Members[len(g.Members)-1]
			}
			about = strings.TrimSpace(fmt.Sprintf("%s Reaches %s: %s. A single name reaches only that one.", about, reach, names))
		}
		if about != "" {
			out = append(out, k+": "+about)
		}
	}
	return strings.Join(out, "\n")
}

func (b *Bridge) tools(agent string) []any {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := obj{"type": "string", "minLength": 1}
	out := []any{}
	add := func(name, description string, properties obj, required ...string) {
		out = append(out, obj{"name": name, "description": description, "inputSchema": obj{"type": "object", "properties": properties, "required": required, "additionalProperties": true}}) // The host adds the session.
	}
	about := map[string]string{
		"send_message": "Tell somebody something. No answer comes back.",
		"ask":          "Ask somebody. The answer arrives later as a new message, so end your turn after asking.",
		"hand_over":    "Give work to another agent. The result arrives later as a new message, so end your turn afterwards.",
	}
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		to := b.contacts(agent, actions[name])
		grows := b.system.Agents[agent].Creation != nil // Then there will be more.
		if len(to) == 0 && !grows {
			continue
		}
		address := obj{"type": "string", "description": b.who(to, actions[name])}
		if !grows && !slices.ContainsFunc(to, func(k string) bool { _, ok := b.system.Groups[k]; return ok }) {
			address["enum"] = to
		}
		p := obj{"to": address, "message": text,
			"urgent":  obj{"type": "boolean", "description": "True only if it cannot wait for what the other one does now."},
			"expires": obj{"type": "string", "pattern": spec.DurationPattern, "description": "Drop the message if it does not arrive within this time, such as 2h. Leave it out if it stays useful."}}
		if name == "hand_over" {
			p["title"] = text
			add(name, about[name], p, "to", "title", "message")
			continue
		}
		add(name, about[name], p, "to", "message")
	}
	reply := obj{"message_id": text, "message": text, "failed": obj{"type": "boolean", "description": "True if you could not do it."}}
	what := "Answer a message that asks you something or gives you work."
	if s := b.system.Agent(agent).Result; s != nil {
		reply["data"] = s
		what += " Finished work needs data."
	}
	add("reply", what, reply, "message_id", "message")
	if len(b.contacts(agent, Request))+len(b.contacts(agent, Delegate)) > 1 {
		add("cancel", "Withdraw a question or work that you gave to another agent.", obj{"message_id": text}, "message_id")
	}
	if c := b.system.Agents[agent].Creation; c != nil {
		name := obj{"type": "string", "pattern": spec.KeyPattern, "description": "A new name, such as acme."}
		p, required := obj{"name": name}, []string{"name"}
		if len(c.Agents) > 0 {
			p["kind"] = obj{"type": "string", "enum": c.Agents, "description": strings.TrimSpace("What the new agent is. " + b.kinds(c.Agents))}
			p["about"] = obj{"type": "string", "description": "What this one is about, such as: Client: Acme."}
		}
		if c.AnyInstructions {
			p["instructions"] = obj{"type": "string", "description": "What an agent with a new role does. Only without a kind."}
			if own := b.system.Agents[agent].Capabilities; len(own) > 0 {
				p["capabilities"] = obj{"type": "array", "items": obj{"type": "string", "enum": own}, "description": "Which of your own tools an agent with a new role gets."}
			}
		} else {
			required = append(required, "kind")
		}
		add("add_agent", fmt.Sprintf("Add an agent to the team that stays. You may have %d at the same time.", c.Max), p, required...)
		add("remove_agent", "Remove an agent that you added. Its open work ends.", obj{"name": name}, "name")
	}
	return out
}

func (b *Bridge) kinds(groups []string) string {
	var out []string
	for _, k := range groups {
		if d := b.system.Agent(k).Description; d != "" {
			out = append(out, k+": "+d)
		}
	}
	return strings.Join(out, "\n")
}

type input struct {
	To        string         `json:"to"`
	Title     string         `json:"title"`
	Message   string         `json:"message"`
	MessageID string         `json:"message_id"`
	Failed    bool           `json:"failed"`
	Data      map[string]any `json:"data"`
	Urgent    bool           `json:"urgent"`
	Expires   string         `json:"expires"`

	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	About        string   `json:"about"`
	Instructions string   `json:"instructions"`
	Capabilities []string `json:"capabilities"`

	// Session is the history that the call comes from. The host adds it to every
	// call and overwrites what an agent wrote there.
	Session string `json:"session"`
}

// from finds the place of a call.
func (b *Bridge) from(agent, session string) (Place, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var places []Place
	for at := range b.at {
		if at.Agent != agent {
			continue
		}
		if places = append(places, at); session != "" && b.Session(at) == session {
			return at, nil
		}
	}
	main := Place{Agent: agent}
	switch {
	case session == b.Session(main):
		return main, nil
	case session != "":
		return main, errors.New("this conversation gets no message now")
	case len(places) == 1:
		return places[0], nil // Nothing to mix up.
	case len(places) > 1:
		return main, errors.New("it is not clear which conversation this belongs to")
	}
	return main, nil
}

// call runs one tool for an agent. Its error is meant for the agent.
func (b *Bridge) call(at Place, name string, in input) (string, error) {
	agent := at.Agent
	switch name {
	case "add_agent":
		return b.hire(agent, in)
	case "remove_agent":
		return b.remove(agent, in.Name)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Stopped[agent] {
		return "", errors.New("you are stopped")
	}
	var topic *Message
	if list := b.topics(at); len(list) > 0 {
		topic = list[len(list)-1]
	}
	switch name {
	case "reply":
		return b.reply(at, in)
	case "cancel":
		m := b.find(in.MessageID)
		if m == nil || m.From != agent || m.Conversation != at.Conversation || !m.open() {
			return "", errors.New("you have no open message with this id")
		}
		running := m.Status == "working"
		m.Status = "cancelled"
		if running {
			return "Cancelled.", b.add(&Message{From: system, To: m.To, Kind: Notice, Chain: m.Chain, Conversation: m.Conversation, Text: fmt.Sprintf("%s withdrew %s (%s). Stop working on it.", agent, m.ID, first(m.Title, m.Text))})
		}
		return "Cancelled.", b.save()
	}
	kind, ok := actions[name]
	if !ok {
		return "", fmt.Errorf("unknown tool %s", name)
	}
	if !b.system.MayContact(agent, kind, in.To) {
		return "", fmt.Errorf("you may not contact %q this way. You can reach: %s", in.To, strings.Join(b.contacts(agent, kind), ", "))
	}
	if strings.TrimSpace(in.Message) == "" || kind == Delegate && strings.TrimSpace(in.Title) == "" {
		return "", errors.New("the message and the title of work cannot be empty")
	}
	m := Message{From: agent, Kind: kind, Title: in.Title, Text: in.Message, Conversation: at.Conversation, Urgent: in.Urgent}
	if topic != nil {
		m.Cause, m.Chain, m.Urgent = topic.ID, topic.Chain, in.Urgent || topic.Urgent
	}
	if in.Expires != "" {
		d, err := spec.Duration(in.Expires)
		if err != nil {
			return "", fmt.Errorf("expires: %w", err)
		}
		m.Expires = b.now().Add(d)
	}
	if strings.HasPrefix(in.To, "@") {
		b.say(&Said{Agent: agent, To: in.To, Text: in.Message, Question: kind == Request, Open: kind == Request, Cause: m.Cause, Conversation: at.Conversation, Urgent: m.Urgent})
		return in.To + " can see it.", b.save()
	}
	to := b.spread(agent, in.To, at.Conversation, kind != Send)
	if len(to) == 0 {
		return "", fmt.Errorf("there is nobody else in %s", in.To)
	}
	var sent []string
	for _, k := range to {
		one := m
		one.To = k
		if err := b.add(&one); err != nil {
			return "", err
		}
		sent = append(sent, one.ID)
	}
	if to[0] == in.To {
		return fmt.Sprintf("Sent as %s.", sent[0]), nil
	}
	return fmt.Sprintf("Sent to %s as %s.", strings.Join(to, ", "), strings.Join(sent, ", ")), nil
}

// mayAdd checks a new agent against the rights of the one that adds it.
func (b *Bridge) mayAdd(a Added) error {
	c := b.system.Agents[a.By].Creation
	if c == nil {
		return errors.New("you may not add agents")
	}
	if a.Group != "" && !slices.Contains(c.Agents, a.Group) || a.Group == "" && !c.AnyInstructions {
		return fmt.Errorf("you may not add this. You can add: %s", strings.Join(c.Agents, ", "))
	}
	own := 0
	for _, x := range b.s.Added {
		if x.By == a.By {
			own++
		}
	}
	if own >= c.Max {
		return fmt.Errorf("you may have %d agents at the same time and have them. Remove one first", c.Max)
	}
	depth := 1
	for by := a.By; ; depth++ {
		i := slices.IndexFunc(b.s.Added, func(x Added) bool { return x.Name == by })
		if i < 0 {
			break
		}
		by = b.s.Added[i].By
	}
	if l := b.system.Limits; l != nil && l.Depth > 0 && depth > l.Depth {
		return errors.New("an agent that was added itself may not add more here")
	}
	return nil
}

func (b *Bridge) hire(agent string, in input) (string, error) {
	b.grow.Lock()
	defer b.grow.Unlock()
	host, ok := b.host.(Grower)
	if !ok {
		return "", errors.New("this runtime cannot add agents while it runs")
	}
	a := Added{Name: in.Name, By: agent, Group: in.Kind, About: in.About, Instructions: in.Instructions, Capabilities: in.Capabilities}
	b.mu.Lock()
	next, err := b.system, b.mayAdd(a)
	if a.Group != "" && (a.Instructions != "" || len(a.Capabilities) > 0) {
		err = fmt.Errorf("an agent of the kind %s is already described. Only choose its name and what it is about", a.Group)
	}
	if err == nil {
		next, err = a.to(b.system)
	}
	ctx := b.ctx
	b.mu.Unlock()
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The host connects the new agent to the bridge, so it has to be known.
	b.mu.Lock()
	before := b.system
	b.system, b.wake[a.Name] = next, make(chan struct{}, 1)
	b.mu.Unlock()
	err = host.Grow(ctx, next, a.Name)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.system = before
		delete(b.wake, a.Name)
		return "", errors.Join(fmt.Errorf("the runtime could not add it: %w", err), b.dropRemoved(), b.save())
	}
	b.s.Added = append(b.s.Added, a)
	if b.ctx != nil {
		b.start(a.Name)
	}
	return a.Name + " is part of the team now. Write to it by this name.", b.save()
}

func (b *Bridge) remove(agent, name string) (string, error) {
	b.grow.Lock()
	defer b.grow.Unlock()
	b.mu.Lock()
	i := slices.IndexFunc(b.s.Added, func(a Added) bool { return a.Name == name && a.By == agent })
	if i < 0 {
		b.mu.Unlock()
		return "", fmt.Errorf("you did not add an agent called %q", name)
	}
	if slices.ContainsFunc(b.s.Added, func(a Added) bool { return a.By == name }) {
		b.mu.Unlock()
		return "", fmt.Errorf("%s has added agents itself. They have to go first", name)
	}
	b.s.Added = slices.Delete(b.s.Added, i, i+1)
	b.system = b.system.Without(name)
	next := b.system
	if off := b.off[name]; off != nil {
		off()
	}
	delete(b.off, name)
	delete(b.wake, name)
	maps.DeleteFunc(b.s.Keeper, func(_, k string) bool { return k == name })
	err := errors.Join(b.dropRemoved(), b.save())
	b.mu.Unlock()
	if host, ok := b.host.(Grower); ok && err == nil {
		err = host.Shrink(context.Background(), next, name)
	}
	return name + " is removed.", err
}

func (b *Bridge) reply(at Place, in input) (string, error) {
	agent := at.Agent
	m := b.find(in.MessageID)
	if m == nil || m.place() != at || m.Status == "" {
		return "", errors.New("no message with this id waits for your answer")
	}
	if m.Status != "working" {
		return "", fmt.Errorf("%s is already %s", m.ID, m.Status)
	}
	if strings.TrimSpace(in.Message) == "" {
		return "", errors.New("the message cannot be empty")
	}
	s := b.system.Agent(agent).Result
	if s != nil && m.Kind == Delegate && !in.Failed {
		if in.Data == nil {
			return "", errors.New("finished work needs data")
		}
		if err := s.Accepts(in.Data); err != nil {
			return "", fmt.Errorf("the data does not fit: %w. Correct it and reply again", err)
		}
	}
	m.Status, m.Result = "done", in.Data
	if in.Failed {
		m.Status = "failed"
	}
	if strings.HasPrefix(m.From, "@") {
		b.say(&Said{Agent: agent, To: m.From, Conversation: at.Conversation, Text: in.Message})
		return "Done.", b.save()
	}
	return "Sent.", b.add(&Message{From: agent, To: m.From, Kind: Answer, Text: in.Message, Data: in.Data, Replies: m.ID, Chain: m.Chain, Conversation: m.Conversation, Urgent: m.Urgent})
}

// ServeHTTP is one MCP server per agent, at /{agent}.
func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	agent := strings.Trim(r.URL.Path, "/")
	w.Header().Set("Content-Type", "application/json")
	if _, ok := b.System().Agents[agent]; !ok || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.Token(agent))) != 1 {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "{}", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		ID     any
		Method string
		Params struct {
			Name            string
			Arguments       json.RawMessage
			ProtocolVersion string
		}
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil {
		http.Error(w, "{}", http.StatusBadRequest)
		return
	}
	if in.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(key string, v any) {
		_ = json.NewEncoder(w).Encode(obj{"jsonrpc": "2.0", "id": in.ID, key: v})
	}
	switch in.Method {
	case "initialize":
		reply("result", obj{"protocolVersion": in.Params.ProtocolVersion, "capabilities": obj{"tools": obj{}}, "serverInfo": obj{"name": "team", "version": "0.1.0"}})
	case "ping":
		reply("result", obj{})
	case "tools/list":
		reply("result", obj{"tools": b.tools(agent)})
	case "tools/call":
		var args input
		read := json.NewDecoder(bytes.NewReader(in.Params.Arguments))
		read.DisallowUnknownFields()
		err := read.Decode(&args)
		var text string
		var at Place
		if err == nil {
			at, err = b.from(agent, args.Session)
		}
		if err == nil {
			text, err = b.call(at, in.Params.Name, args)
		}
		if err != nil {
			// Some hosts pause a server after a few errors. A refusal is none: the
			// server works, and other calls must get through.
			text = "Refused: " + err.Error()
		}
		reply("result", obj{"content": []any{obj{"type": "text", "text": text}}, "isError": false})
	default:
		reply("error", obj{"code": -32601, "message": "unknown method"})
	}
}
