// Package openclaw runs a system on OpenClaw.
package openclaw

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

//go:embed runtime.yaml guard client.mjs
var files embed.FS

// Runtime says what this adapter supports.
func Runtime() spec.Runtime {
	b, _ := files.ReadFile("runtime.yaml")
	r, err := spec.ParseRuntime(b)
	if err != nil {
		panic(err)
	}
	return r
}

type obj = map[string]any

// Build returns the files for an OpenClaw state folder. Secrets stay in the
// environment variables that the local file names.
func Build(sys spec.System, l spec.Local, dir string) (map[string][]byte, error) {
	return compose(sys, l, dir, false)
}

// compose also builds a system on OpenClaw as it comes: with its own tools,
// skills, plugins and workspace files.
func compose(sys spec.System, l spec.Local, dir string, full bool) (map[string][]byte, error) {
	if err := spec.Blocked(Runtime().Compare(sys, l)); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	servers, providers, entries, rules := obj{}, obj{}, obj{}, obj{}
	for _, k := range slices.Sorted(maps.Keys(sys.Capabilities)) {
		b, c := l.Capabilities[k], sys.Capabilities[k]
		if b.MCP == nil {
			return nil, fmt.Errorf("capabilities.%s: OpenClaw needs an MCP server", k)
		}
		s := obj{}
		if b.MCP.URL != "" {
			s["url"], s["transport"] = b.MCP.URL, "streamable-http"
			if b.MCP.TokenEnv != "" {
				s["headers"] = obj{"Authorization": "Bearer ${" + b.MCP.TokenEnv + "}"}
			}
		} else {
			env := obj{}
			for _, name := range b.MCP.Env {
				env[name] = "${" + name + "}"
			}
			s["command"], s["args"], s["env"] = b.MCP.Command, b.MCP.Args, env
		}
		if len(c.Tools) > 0 {
			var include []string
			for name := range c.Tools {
				include = append(include, l.ToolName(k, name))
			}
			slices.Sort(include)
			s["toolFilter"] = obj{"include": include}
		}
		servers[k] = s
	}
	names := slices.Sorted(maps.Keys(sys.Agents))
	for i, k := range names {
		a := sys.Agent(k)
		name := a.Model
		if name == "" {
			name = spec.DefaultModel
		}
		m, ok := l.Models[name]
		if !ok {
			return nil, fmt.Errorf("models.%s: missing in the local file", name)
		}
		if m.URL != "" {
			p, _ := providers[m.Provider].(obj)
			if p == nil {
				p = obj{"baseUrl": m.URL, "api": "openai-completions", "models": []any{}, "request": obj{"allowPrivateNetwork": true}}
				if m.KeyEnv != "" {
					p["apiKey"] = "${" + m.KeyEnv + "}"
				}
				providers[m.Provider] = p
			}
			list := p["models"].([]any)
			if !slices.ContainsFunc(list, func(x any) bool { return x.(obj)["id"] == m.Model }) {
				p["models"] = append(list, obj{"id": m.Model, "name": m.Model, "input": []string{"text"}, "contextWindow": 200000, "maxTokens": 8000})
			}
		}
		var c spec.Communication
		if a.Communication != nil {
			c = *a.Communication
		}
		workers := append(slices.Clone(c.Request), c.Delegate...)
		slices.Sort(workers)
		workers = list(slices.Compact(workers))
		allow, open, tools := []string{"sessions_send", "sessions_spawn", "sessions_yield", "subagents"}, []string{}, obj{}
		for _, cap := range a.Capabilities {
			if len(sys.Capabilities[cap].Tools) == 0 {
				open = append(open, cap)
				allow = append(allow, cap+"__*")
			}
			for name := range sys.Capabilities[cap].Tools {
				full := cap + "__" + l.ToolName(cap, name)
				tools[full] = sys.Effect(k, cap, name)
				if tools[full] != "deny" {
					allow = append(allow, full)
				}
			}
		}
		slices.Sort(allow)
		rules[k] = obj{"send": list(c.Send), "request": list(c.Request), "delegate": list(c.Delegate), "tools": tools, "open": open}
		if a.Result != nil {
			rules[k].(obj)["result"] = a.Result
		}
		entry := obj{
			"name": a.Name, "workspace": filepath.Join(dir, "workspace", k), "model": m.Provider + "/" + m.Model,
			"tools":     obj{"allow": allow, "agentToAgent": obj{"send": list(c.Send)}},
			"subagents": obj{"allowAgents": workers, "requireAgentId": true, "delegateToolsTo": workers, "delegateToolsWithoutOwnAllowlist": true},
			"skills":    []string{},
		}
		if full {
			rules[k].(obj)["full"] = true
			delete(entry, "tools")
			delete(entry, "skills")
			entry["subagents"] = obj{"allowAgents": append(slices.Clone(workers), k)}
		}
		if a.Description != "" {
			entry["description"] = a.Description
		}
		if k == sys.Entry || sys.Entry == "" && i == 0 {
			entry["default"] = true
		}
		entries[k] = entry
		out[path.Join("workspace", k, "AGENTS.md")] = []byte(instructions(sys, k) + "\n")
	}
	guard, err := files.ReadDir("guard")
	if err != nil {
		return nil, err
	}
	for _, f := range guard {
		if out["guard/"+f.Name()], err = files.ReadFile("guard/" + f.Name()); err != nil {
			return nil, err
		}
	}
	config := obj{
		"gateway": obj{"mode": "local", "bind": "loopback", "auth": obj{"mode": "token", "token": "${OPENCLAW_GATEWAY_TOKEN}"}, "http": obj{"endpoints": obj{"chatCompletions": obj{"enabled": true}}}},
		"agents":  obj{"defaults": obj{"skipBootstrap": true, "heartbeat": obj{"every": "0m"}}, "entries": entries},
		"tools":   obj{"profile": "full", "toolSearch": false, "codeMode": false, "sessions": obj{"visibility": "tree"}},
		"mcp":     obj{"servers": servers},
		"plugins": obj{"allow": []string{"agent-system-guard"}, "load": obj{"paths": []string{filepath.Join(dir, "guard")}}, "entries": obj{"agent-system-guard": obj{"enabled": true, "hooks": obj{"allowConversationAccess": true}, "config": obj{"agents": rules, "schedules": schedules(sys)}}}},
	}
	if full {
		delete(config["agents"].(obj), "defaults")
		delete(config["plugins"].(obj), "allow")
		config["tools"] = obj{"profile": "full"}
	}
	if len(providers) > 0 {
		config["models"] = obj{"providers": providers}
	}
	b, err := json.MarshalIndent(config, "", "  ")
	out["openclaw.json"] = append(b, '\n')
	return out, err
}

// schedules lists the jobs of the OpenClaw scheduler, which the guard adds when
// OpenClaw starts.
func schedules(sys spec.System) []any {
	out := []any{}
	for _, k := range slices.Sorted(maps.Keys(sys.Triggers)) {
		t := sys.Triggers[k]
		if t.Schedule == nil {
			continue
		}
		times, zone := cron(*t.Schedule)
		out = append(out, obj{"name": k, "agent": t.Agent, "title": t.Title, "message": t.Message, "paused": t.Paused, "cron": times, "timezone": zone})
	}
	return out
}

// cron returns the cron expressions of a schedule and their time zone. L is the
// last day of a month.
func cron(s spec.Schedule) ([]string, string) {
	zone := s.Timezone
	if zone == "" {
		zone = "UTC"
	}
	hour, minute := 0, 0
	_, _ = fmt.Sscanf(s.At, "%d:%d", &hour, &minute)
	at := fmt.Sprintf("%d %d", minute, hour)
	switch {
	case s.Every == "hour":
		// OpenClaw leaves out the hour that comes twice when clocks go back. UTC
		// has none. Only the minutes of the zone matter here.
		if place, err := time.LoadLocation(zone); err == nil {
			_, winter := time.Date(2027, 1, 1, 0, 0, 0, 0, place).Zone()
			_, summer := time.Date(2027, 7, 1, 0, 0, 0, 0, place).Zone()
			if (winter-summer)%3600 == 0 {
				minute, zone = ((minute-winter/60)%60+60)%60, "UTC"
			}
		}
		return []string{fmt.Sprintf("%d * * * *", minute)}, zone
	case s.Every == "week":
		var days []string
		for i, d := range spec.Weekdays {
			if slices.Contains(s.On, d) {
				days = append(days, fmt.Sprint((i+1)%7))
			}
		}
		return []string{at + " * * " + strings.Join(days, ",")}, zone
	case s.Every == "month" && s.Day == 31:
		return []string{at + " L * *"}, zone
	case s.Every == "month" && s.Day > 28:
		return []string{fmt.Sprintf("%s %d 1,3-12 *", at, s.Day), at + " L 2 *"}, zone
	case s.Every == "month":
		return []string{fmt.Sprintf("%s %d * *", at, s.Day)}, zone
	}
	return []string{at + " * * *"}, zone
}

// list keeps an empty list visible in JSON.
func list(s []string) []string { return append([]string{}, s...) }

// instructions tells an agent whom it can contact with which tool.
func instructions(sys spec.System, k string) string {
	a := sys.Agent(k)
	var b strings.Builder
	b.WriteString(strings.TrimSpace(a.Instructions))
	c := a.Communication
	if c != nil && len(c.Send)+len(c.Request)+len(c.Delegate) > 0 {
		b.WriteString("\n\n## Your team\n")
		people := func(names []string, how string) {
			for _, n := range names {
				x := sys.Agent(n)
				fmt.Fprintf(&b, "\n- %s (`%s`): %s%s", x.Name, n, how, map[bool]string{true: "", false: " " + x.Description}[x.Description == ""])
			}
		}
		people(c.Send, "tell something with `sessions_send` and `timeoutSeconds: 0`.")
		people(c.Request, "ask something with `sessions_spawn`, without a `label`. The answer arrives as a message.")
		people(c.Delegate, "hand over work with `sessions_spawn`, with a short title as `label`. The result arrives as a message.")
	}
	// OpenClaw tells every agent the folder it runs in.
	b.WriteString("\n\n## Names\n\nThe workspace folder belongs to the program that runs you. Pass on the names of documents and files exactly as you got them.")
	b.WriteString("\n\n## Finished work\n\nStart your last answer with `FAILED:` if you could not do the work.")
	if a.Result != nil {
		s, _ := json.Marshal(a.Result)
		fmt.Fprintf(&b, " Otherwise end it with one JSON code block that fits this schema:\n\n```json\n%s\n```", s)
	}
	return b.String()
}
