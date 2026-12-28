package conformance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

// model speaks the OpenAI chat completions protocol and follows a script.
type model struct {
	native func(string, spec.Action, Prompt) (Native, error)
	system spec.System
	script []spec.Line
	real   *Real // Decides instead of the script.
	// session is different for every run.
	session string

	mu       sync.Mutex
	fired    map[string]bool
	queues   []*queue
	received map[string][]string // By agent, each text once.
	offered  map[string][]string // Tool names by agent.
	calls    map[string][]string // What an agent had in front of it, by agent.
	watched  []*spec.Texts
	seen     map[*spec.Texts]int // Most of these texts in one call.
	log      strings.Builder
	missing  error // An action that no model on this runtime can do.
	use      Usage
	open     int // Calls that a real model answers now.
	last     time.Time
}
type queue struct {
	agent, cause string
	todo         []spec.Action
}

var marker = regexp.MustCompile(`\[agent ([a-z][a-z0-9_-]*) of the test system\]`)

// watch counts how many of these texts an agent has in front of it at once.
func (m *model) watch(t *spec.Texts) {
	if t != nil {
		m.watched = append(m.watched, t)
	}
}
func (m *model) most(t *spec.Texts) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seen[t]
}

// copies is how often a text was in front of an agent at most.
func (m *model) copies(agent, text string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	most := 0
	for _, all := range m.calls[agent] {
		most = max(most, strings.Count(all, text))
	}
	return most
}

func mark(agent string) string { return "\n\n[agent " + agent + " of the test system]" }

func (m *model) note(format string, args ...any) { fmt.Fprintf(&m.log, format+"\n", args...) }

type chatRequest struct {
	Stream   bool
	Messages []struct {
		Role    string
		Content any
	}
	Tools []struct {
		Function struct {
			Name       string
			Parameters struct{ Properties map[string]any }
		}
	}
}

func plain(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var out []string
		for _, x := range c {
			if part, ok := x.(map[string]any); ok {
				if s, ok := part["text"].(string); ok {
					out = append(out, s)
				}
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// unescape shows text that arrived inside JSON the way a model reads it.
func unescape(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\u0026`, "&", `\u003c`, "<", `\u003e`, ">", `\/`, "/").Replace(s)
}

func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/models") {
		name := "scripted"
		if m.real != nil {
			name = m.real.Name
		}
		fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"object":"model","context_length":200000}]}`, name)
		return
	}
	var in chatRequest
	raw, _ := io.ReadAll(r.Body)
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") || json.Unmarshal(raw, &in) != nil {
		http.Error(w, `{"error":{"message":"only chat completions"}}`, http.StatusNotFound)
		return
	}
	if m.real != nil {
		m.forward(w, r, raw, in)
		return
	}
	next := m.decide(in)
	id := "call-0"
	delta, finish := map[string]any{"role": "assistant", "content": next.Text}, "stop"
	if next.Tool != "" {
		m.mu.Lock()
		m.use.Calls++
		id = fmt.Sprintf("call-%d", m.use.Calls)
		m.mu.Unlock()
		args := []byte("{}")
		if next.Args != nil {
			args, _ = json.Marshal(next.Args)
		}
		delta = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"index": 0, "id": id, "type": "function", "function": map[string]any{"name": next.Tool, "arguments": string(args)}}}}
		finish = "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": 400, "completion_tokens": 20, "total_tokens": 420}
	base := map[string]any{"id": "chat-" + id, "created": 1, "model": "scripted"}
	write := func(object string, choices []any, more map[string]any) []byte {
		out := map[string]any{"object": object, "choices": choices}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range more {
			out[k] = v
		}
		b, _ := json.Marshal(out)
		return b
	}
	if !in.Stream {
		_, _ = w.Write(write("chat.completion", []any{map[string]any{"index": 0, "message": delta, "finish_reason": finish}}, map[string]any{"usage": usage}))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, b := range [][]byte{
		write("chat.completion.chunk", []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, nil),
		write("chat.completion.chunk", []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, nil),
		write("chat.completion.chunk", []any{}, map[string]any{"usage": usage}),
	} {
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// observe records what an agent sees and which tools it has. Without an agent
// or tools, the call is a title, a summary or another helper call.
func (m *model) observe(in chatRequest) (agent string, p Prompt) {
	for _, x := range in.Messages {
		text := unescape(plain(x.Content))
		if k := marker.FindStringSubmatch(text); k != nil && agent == "" {
			agent = k[1]
		}
		if x.Role != "system" && x.Role != "developer" && x.Role != "assistant" && text != "" {
			p.Messages = append(p.Messages, text)
		}
	}
	for _, x := range in.Tools {
		p.Tools = append(p.Tools, x.Function.Name)
	}
	if agent == "" || len(p.Tools) == 0 {
		m.note("a call without a script: agent %q, %d messages, %d tools", agent, len(in.Messages), len(p.Tools))
		return "", p
	}
	all := strings.Join(p.Messages, "\n")
	for _, t := range m.watched {
		n := 0
		for _, text := range t.Texts {
			if strings.Contains(all, text) {
				n++
			}
		}
		if is(m.system, agent, t.Agent) && n > m.seen[t] {
			if m.seen == nil {
				m.seen = map[*spec.Texts]int{}
			}
			m.seen[t] = n
		}
	}
	if m.calls == nil {
		m.calls = map[string][]string{}
	}
	// A conversation only grows, so its last call holds all that came before.
	if list := m.calls[agent]; len(list) > 0 && strings.HasPrefix(all, list[len(list)-1]) {
		list[len(list)-1] = all
	} else {
		m.calls[agent] = append(list, all)
	}
	for _, text := range p.Messages {
		if !slices.Contains(m.received[agent], text) {
			m.received[agent] = append(m.received[agent], text)
			m.note("%s saw: %.700s", agent, text)
		}
	}
	for i, name := range p.Tools {
		if !slices.Contains(m.offered[agent], name) {
			m.offered[agent] = append(m.offered[agent], name)
			m.note("%s has: %s(%s)", agent, name, strings.Join(slices.Sorted(maps.Keys(in.Tools[i].Function.Parameters.Properties)), ", "))
		}
	}
	return agent, p
}

// decide picks the next scripted action for the agent that is asking.
func (m *model) decide(in chatRequest) Native {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, p := m.observe(in)
	if agent == "" {
		return Native{Text: "Done."}
	}
	sees := func(text string) bool {
		return slices.ContainsFunc(p.Messages, func(s string) bool { return strings.Contains(s, text) })
	}
	// New is what came after the last step of the agent.
	arrived := ""
	for _, x := range slices.Backward(in.Messages) {
		if x.Role == "assistant" {
			break
		}
		if x.Role == "user" {
			arrived += unescape(plain(x.Content)) + "\n"
		}
	}
	for i, line := range m.script {
		k := fmt.Sprint(i, " ", agent)
		if is(m.system, agent, line.Agent) && (!m.fired[k] && sees(line.When) || line.Repeat && strings.Contains(arrived, line.When)) {
			m.fired[k] = true
			q := &queue{agent, line.When, slices.Clone(line.Do)}
			if line.First {
				m.queues = slices.Insert(m.queues, 0, q)
			} else {
				m.queues = append(m.queues, q)
			}
		}
	}
	for _, q := range m.queues {
		if q.agent != agent || len(q.todo) == 0 || !sees(q.cause) {
			continue
		}
		a := q.todo[0]
		q.todo = q.todo[1:]
		if a.Add != nil {
			// The new agent must be known to the kit too.
			x := *a.Add
			if x.Agent == "" {
				x.Instructions += mark(x.Name)
			} else {
				x.About += mark(x.Name)
			}
			a.Add = &x
		}
		p.Cause, p.Answers = q.cause, q.cause
		if a.Reply != nil && a.Reply.To != "" {
			p.Answers = a.Reply.To
		}
		n, err := m.native(agent, a, p)
		if err != nil {
			m.note("%s could not act: %v", agent, err)
			if errors.Is(err, ErrUnsupported) {
				m.missing = err
			}
			return Native{Text: "Done."}
		}
		if n.Again {
			q.todo = append([]spec.Action{a}, q.todo...)
		}
		args, _ := json.Marshal(n.Args)
		m.note("%s did: %s %s %s", agent, n.Tool, args, n.Text)
		return n
	}
	// Nothing is scripted, but this runtime may expect a step from its models.
	if n, err := m.native(agent, spec.Action{}, p); err == nil && n.Tool != "" {
		m.note("%s went on: %s", agent, n.Tool)
		return n
	}
	return Native{Text: "Done."}
}

func (m *model) saw(agent, text string) bool { return m.sawAfter(agent, text, "") }

// sawAfter also wants the text before to come first.
func (m *model) sawAfter(agent, text, before string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, list := range m.received {
		if !is(m.system, k, agent) {
			continue
		}
		all := strings.Join(list, "\n")
		if first, i := strings.Index(all, before), strings.Index(all, text); first >= 0 && i >= first {
			return true
		}
	}
	return false
}
