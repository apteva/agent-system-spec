package bridge

import (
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

// contacts lists whom an agent can reach with a kind of message.
func (b *Bridge) contacts(agent, kind string) []string {
	var out []string
	for _, k := range append([]string{spec.Owner}, slices.Sorted(maps.Keys(b.system.Agents))...) {
		if b.system.MayContact(agent, kind, k) {
			out = append(out, k)
		}
	}
	return out
}

func (b *Bridge) tools(agent string) []any {
	text := obj{"type": "string", "minLength": 1}
	out := []any{}
	add := func(name, description string, properties obj, required ...string) {
		out = append(out, obj{"name": name, "description": description, "inputSchema": obj{"type": "object", "properties": properties, "required": required, "additionalProperties": false}})
	}
	about := map[string]string{
		"send_message": "Tell somebody something. No answer comes back.",
		"ask":          "Ask somebody. The answer arrives later as a new message, so end your turn after asking.",
		"hand_over":    "Give work to another agent. The result arrives later as a new message, so end your turn afterwards.",
	}
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		to := b.contacts(agent, actions[name])
		if len(to) == 0 {
			continue
		}
		var who []string
		for _, k := range to {
			if d := b.system.Agent(k).Description; k != spec.Owner && d != "" {
				who = append(who, k+": "+d)
			}
		}
		p := obj{"to": obj{"type": "string", "enum": to, "description": strings.Join(who, "\n")}, "message": text}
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
	return out
}

type input struct {
	To        string         `json:"to"`
	Title     string         `json:"title"`
	Message   string         `json:"message"`
	MessageID string         `json:"message_id"`
	Failed    bool           `json:"failed"`
	Data      map[string]any `json:"data"`
}

// call runs one tool for an agent. Its error is meant for the agent.
func (b *Bridge) call(agent, name string, in input) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Stopped[agent] {
		return "", errors.New("you are stopped")
	}
	topic := b.current[agent]
	switch name {
	case "reply":
		return b.reply(agent, in)
	case "cancel":
		m := b.find(in.MessageID)
		if m == nil || m.From != agent || m.Status != "open" && m.Status != "working" {
			return "", errors.New("you have no open message with this id")
		}
		running := m.Status == "working"
		m.Status = "cancelled"
		if running {
			return "Cancelled.", b.add(&Message{From: system, To: m.To, Kind: Notice, Chain: m.Chain, Text: fmt.Sprintf("%s withdrew %s (%s). Stop working on it.", agent, m.ID, first(m.Title, m.Text))})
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
	m := &Message{From: agent, To: in.To, Kind: kind, Title: in.Title, Text: in.Message}
	if topic != nil {
		m.Cause, m.Chain = topic.ID, topic.Chain
	}
	if in.To == spec.Owner {
		b.s.Said = append(b.s.Said, &Said{Agent: agent, Text: in.Message, Question: kind == Request, Open: kind == Request, Cause: m.Cause})
		return "The owner can see it.", b.save()
	}
	if err := b.add(m); err != nil {
		return "", err
	}
	return fmt.Sprintf("Sent as %s.", m.ID), nil
}

func (b *Bridge) reply(agent string, in input) (string, error) {
	m := b.find(in.MessageID)
	if m == nil || m.To != agent || m.Status == "" {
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
		b.s.Said = append(b.s.Said, &Said{Agent: agent, Text: in.Message})
		return "Done.", b.save()
	}
	return "Sent.", b.add(&Message{From: agent, To: m.From, Kind: Answer, Text: in.Message, Data: in.Data, Replies: m.ID, Chain: m.Chain})
}

// ServeHTTP is one MCP server per agent, at /{agent}.
func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	agent := strings.Trim(r.URL.Path, "/")
	w.Header().Set("Content-Type", "application/json")
	if _, ok := b.system.Agents[agent]; !ok || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.Token(agent))) != 1 {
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
		err := json.Unmarshal(in.Params.Arguments, &args)
		text := ""
		if err == nil {
			text, err = b.call(agent, in.Params.Name, args)
		}
		if err != nil {
			text = err.Error()
		}
		reply("result", obj{"content": []any{obj{"type": "text", "text": text}}, "isError": err != nil})
	default:
		reply("error", obj{"code": -32601, "message": "unknown method"})
	}
}
