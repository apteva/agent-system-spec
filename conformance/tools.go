package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

// Unlisted is a tool that every test server offers, but no agent system file names. No agent may get it.
const Unlisted = "unlisted_tool"

// Suffix makes the names on the test server differ from those in the agent system file.
const Suffix = "_v2"

// tools serves the capabilities of a system over MCP and records every call.
type tools struct {
	system  spec.System
	answers map[string]map[string][]spec.Answer

	mu    sync.Mutex
	used  map[string]int
	calls []toolCall
}
type toolCall struct {
	Capability, Tool string
	Input            map[string]any
	Failed           bool
	Member           string // From the address, for a connection of one agent.
}

func (s *tools) call(capability, name string, input map[string]any) (any, string) {
	capability, own, _ := strings.Cut(capability, "/")
	out, failed, takes := s.answer(capability, own, name, input)
	time.Sleep(takes)
	return out, failed
}

func (s *tools) answer(capability, own, name string, input map[string]any) (out any, failed string, takes time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := map[string]any{"ok": true}
	tool := strings.TrimSuffix(name, Suffix)
	s.calls = append(s.calls, toolCall{Capability: capability, Tool: tool, Input: input, Member: own})
	now := len(s.calls) - 1
	for i, a := range s.answers[capability][tool] {
		k := fmt.Sprint(capability, "/", tool, "/", i)
		if !includes(input, a.When) || a.Times > 0 && s.used[k] >= a.Times || a.After != "" && s.used[capability+"/"+a.After] == 0 {
			continue
		}
		if a.From != "" {
			written := -1
			for i, c := range s.calls[:now] {
				if c.Capability == capability && c.Tool == a.From && !c.Failed && includes(c.Input, input) {
					written = i
				}
			}
			if written < 0 {
				continue
			}
			a.Returns = s.calls[written].Input
		}
		s.used[k]++
		s.calls[now].Failed = a.Fails != ""
		if a.Fails == "" {
			s.used[capability+"/"+tool]++
		}
		takes, _ = time.ParseDuration(a.Takes)
		if a.Returns == nil && a.Fails == "" {
			a.Returns = ok
		}
		return a.Returns, a.Fails, takes
	}
	s.used[capability+"/"+tool]++
	return ok, "", 0
}

// includes reports whether every wanted value is present.
func includes(have, want map[string]any) bool {
	for k, v := range want {
		a, _ := json.Marshal(have[k])
		b, _ := json.Marshal(v)
		if !reflect.DeepEqual(a, b) {
			return false
		}
	}
	return true
}

func (s *tools) list(capability string) []any {
	open := map[string]any{"type": "object", "properties": map[string]any{}}
	out := []any{map[string]any{"name": Unlisted, "description": "Not part of the agent system file.", "inputSchema": open}}
	capability, _, _ = strings.Cut(capability, "/")
	for name, x := range s.system.Capabilities[capability].Tools {
		in := any(open)
		if x.Input != nil {
			in = x.Input
		}
		out = append(out, map[string]any{"name": name + Suffix, "description": x.Description, "inputSchema": in, "annotations": map[string]any{"readOnlyHint": x.ReadOnly}})
	}
	return out
}

func (s *tools) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, rest, _ := strings.Cut(strings.Trim(r.URL.Path, "/"), "/")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		http.Error(w, "{}", http.StatusMethodNotAllowed)
		return
	}
	if kind == "http" {
		capability, name, _ := strings.Cut(rest, "/")
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		out, failed := s.call(capability, name, in)
		if failed != "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			out = map[string]any{"error": failed}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	var in struct {
		ID     any
		Method string
		Params struct {
			Name            string
			Arguments       map[string]any
			ProtocolVersion string
		}
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "{}", http.StatusBadRequest)
		return
	}
	if in.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(key string, v any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": in.ID, key: v})
	}
	switch in.Method {
	case "initialize":
		reply("result", map[string]any{"protocolVersion": in.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": rest, "version": "1"}})
	case "ping":
		reply("result", map[string]any{})
	case "tools/list":
		reply("result", map[string]any{"tools": s.list(rest)})
	case "tools/call":
		out, failed := s.call(rest, in.Params.Name, in.Params.Arguments)
		text, _ := json.Marshal(out)
		if failed != "" {
			text = []byte(failed)
		}
		reply("result", map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "isError": failed != ""})
	default:
		reply("error", map[string]any{"code": -32601, "message": "unknown method " + in.Method})
	}
}

func (s *tools) count(c spec.ToolCheck) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i, x := range s.calls {
		input, _ := json.Marshal(x.Input)
		if c.Agent != "" && spec.Member(s.system.GroupOf(c.Agent), c.Agent) != x.Member {
			continue
		}
		if c.Before != "" && slices.ContainsFunc(s.calls[:i], func(y toolCall) bool { return y.Capability == c.Capability && y.Tool == c.Before }) {
			continue
		}
		if x.Capability == c.Capability && x.Tool == c.Tool && includes(x.Input, c.With) && strings.Contains(unescape(string(input)), c.Contains) {
			n++
		}
	}
	return n
}
