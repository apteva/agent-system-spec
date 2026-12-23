package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	team "github.com/apteva/agent-system-spec"
)

// model speaks the OpenAI chat completions protocol and follows a script.
type model struct {
	native func(string, team.Action, Prompt) (Native, error)
	script []team.Line

	mu       sync.Mutex
	fired    map[int]bool
	queues   []*queue
	received map[string][]string // By agent, each text once.
	offered  map[string][]string // Tool names by agent.
	log      strings.Builder
	calls    int
}
type queue struct {
	agent, cause string
	todo         []team.Action
}

var marker = regexp.MustCompile(`\[agent ([a-z][a-z0-9_-]*) of the test team\]`)

func mark(agent string) string { return "\n\n[agent " + agent + " of the test team]" }

func (m *model) note(format string, args ...any) { fmt.Fprintf(&m.log, format+"\n", args...) }

type chatRequest struct {
	Stream   bool
	Messages []struct {
		Role    string
		Content any
	}
	Tools []struct{ Function struct{ Name string } }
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
		fmt.Fprint(w, `{"object":"list","data":[{"id":"scripted","object":"model","context_length":200000}]}`)
		return
	}
	var in chatRequest
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") || json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, `{"error":{"message":"only chat completions"}}`, http.StatusNotFound)
		return
	}
	next := m.decide(in)
	id := "call-0"
	delta, finish := map[string]any{"role": "assistant", "content": next.Text}, "stop"
	if next.Tool != "" {
		m.mu.Lock()
		m.calls++
		id = fmt.Sprintf("call-%d", m.calls)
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

// decide picks the next scripted action for the agent that is asking.
func (m *model) decide(in chatRequest) Native {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent := ""
	p := Prompt{}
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
		// A title, a summary or another helper call.
		m.note("a call without a script: agent %q, %d messages, %d tools", agent, len(in.Messages), len(p.Tools))
		return Native{Text: "Done."}
	}
	for _, text := range p.Messages {
		if !slices.Contains(m.received[agent], text) {
			m.received[agent] = append(m.received[agent], text)
			m.note("%s saw: %.700s", agent, text)
		}
	}
	for _, name := range p.Tools {
		if !slices.Contains(m.offered[agent], name) {
			m.offered[agent] = append(m.offered[agent], name)
		}
	}
	sees := func(text string) bool {
		return slices.ContainsFunc(p.Messages, func(s string) bool { return strings.Contains(s, text) })
	}
	for i, line := range m.script {
		if line.Agent == agent && !m.fired[i] && sees(line.When) {
			m.fired[i] = true
			m.queues = append(m.queues, &queue{agent, line.When, slices.Clone(line.Do)})
		}
	}
	for _, q := range m.queues {
		if q.agent != agent || len(q.todo) == 0 || !sees(q.cause) {
			continue
		}
		a := q.todo[0]
		q.todo = q.todo[1:]
		p.Cause, p.Answers = q.cause, q.cause
		if a.Reply != nil && a.Reply.To != "" {
			p.Answers = a.Reply.To
		}
		n, err := m.native(agent, a, p)
		if err != nil {
			m.note("%s could not act: %v", agent, err)
			return Native{Text: "Done."}
		}
		if n.Again {
			q.todo = append([]team.Action{a}, q.todo...)
		}
		args, _ := json.Marshal(n.Args)
		m.note("%s did: %s %s %s", agent, n.Tool, args, n.Text)
		return n
	}
	// Nothing is scripted, but this runtime may expect a step from its models.
	if n, err := m.native(agent, team.Action{}, p); err == nil && n.Tool != "" {
		m.note("%s went on: %s", agent, n.Tool)
		return n
	}
	return Native{Text: "Done."}
}

func (m *model) saw(agent, text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.received[agent], func(s string) bool { return strings.Contains(s, text) })
}
