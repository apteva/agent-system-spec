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
	// A single instant cannot be expressed as a recurring cron job.
	for k, t := range sys.Triggers {
		if t.Schedule != nil && t.Schedule.Once != "" {
			return nil, fmt.Errorf("trigger %s: one-time schedules are unsupported by this adapter", k)
		}
	}
	if err := spec.Blocked(Runtime().Compare(sys, l)); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	servers, providers, entries, rules := obj{}, obj{}, obj{}, obj{}
	connect := func(k, name string, b spec.Binding) error {
		c := sys.Capabilities[k]
		if b.MCP == nil {
			return fmt.Errorf("capabilities.%s: OpenClaw needs an MCP server", k)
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
		servers[name] = s
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Capabilities)) {
		if slices.Contains(l.Each(), k) {
			continue
		}
		if err := connect(k, k, l.Capabilities[k]); err != nil {
			return nil, err
		}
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
		// everybody replaces a group by its other agents.
		everybody := func(names []string) []string {
			out := []string{}
			for _, n := range names {
				if g, ok := sys.Groups[n]; ok {
					out = append(out, g.Members...)
				} else {
					out = append(out, n)
				}
			}
			slices.Sort(out)
			return slices.DeleteFunc(slices.Compact(out), func(n string) bool { return n == k })
		}
		allow, open, tools := []string{}, []string{}, obj{}
		if len(c.Send) > 0 {
			allow = append(allow, "send_message")
		}
		if len(c.Request) > 0 {
			allow = append(allow, "ask", "cancel")
		}
		if len(c.Delegate) > 0 {
			allow = append(allow, "hand_over", "cancel")
		}
		// Somebody can give it work while it does something else.
		answers := takesWork(sys, k)
		if answers {
			allow = append(allow, "reply", "tell_owner")
		}
		for _, cap := range a.Capabilities {
			server := serverName(sys, l, k, cap)
			if server != cap {
				if err := connect(cap, server, l.For(sys, k).Capabilities[cap]); err != nil {
					return nil, err
				}
			}
			if len(sys.Capabilities[cap].Tools) == 0 {
				open = append(open, server)
				allow = append(allow, server+"__*")
			}
			for name := range sys.Capabilities[cap].Tools {
				full := server + "__" + l.ToolName(cap, name)
				tools[full] = sys.Effect(k, cap, name)
				if tools[full] != "deny" {
					allow = append(allow, full)
				}
			}
		}
		slices.Sort(allow)
		// OpenClaw runs no agent whose list allows nothing that exists.
		access := obj{"allow": slices.Compact(allow)}
		if len(allow) == 0 {
			access = obj{"deny": []string{"*"}}
		}
		rules[k] = obj{"send": append(list(c.Send), everybody(c.Send)...), "request": append(list(c.Request), everybody(c.Request)...), "delegate": append(list(c.Delegate), everybody(c.Delegate)...), "tools": tools, "open": open, "answers": answers}
		if a.Result != nil {
			rules[k].(obj)["result"] = a.Result
		}
		entry := obj{
			"name": a.Name, "workspace": filepath.Join(dir, "workspace", k), "model": m.Provider + "/" + m.Model,
			"tools":  access,
			"skills": []string{},
		}
		if full {
			rules[k].(obj)["full"] = true
			delete(entry, "tools")
			delete(entry, "skills")
			entry["subagents"] = obj{"allowAgents": []string{k}}
		}
		if a.Description != "" {
			entry["description"] = a.Description
		}
		if g := sys.Groups[sys.Entry].Members; k == sys.Entry || sys.Entry == "" && i == 0 || len(g) > 0 && k == g[0] {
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
	// The memory of OpenClaw writes notes from long conversations to files that
	// all conversations of the agent share. It loads even if allow omits it.
	config := obj{
		"gateway": obj{"mode": "local", "bind": "loopback", "auth": obj{"mode": "token", "token": "${OPENCLAW_GATEWAY_TOKEN}"}, "http": obj{"endpoints": obj{"chatCompletions": obj{"enabled": true}}}},
		"agents":  obj{"defaults": obj{"skipBootstrap": true, "heartbeat": obj{"every": "0m"}}, "entries": entries},
		// A message of the owner must not end up in work for another agent, or its
		// answer would go there. The guard brings urgent messages in by itself.
		"messages": obj{"queue": obj{"mode": "followup"}},
		"tools":    obj{"profile": "full", "toolSearch": false, "codeMode": false, "sessions": obj{"visibility": "tree"}},
		"mcp":      obj{"servers": servers},
		"plugins":  obj{"allow": []string{"agent-system-guard"}, "slots": obj{"memory": "none"}, "load": obj{"paths": []string{filepath.Join(dir, "guard")}}, "entries": obj{"agent-system-guard": obj{"enabled": true, "hooks": obj{"allowConversationAccess": true}, "config": obj{"agents": rules, "groups": groups(sys), "schedules": schedules(sys), "events": events(sys)}}}},
	}
	if full {
		delete(config["agents"].(obj), "defaults")
		delete(config["plugins"].(obj), "allow")
		delete(config["plugins"].(obj), "slots")
		config["tools"] = obj{"profile": "full"}
	}
	if len(providers) > 0 {
		config["models"] = obj{"providers": providers}
	}
	b, err := json.MarshalIndent(config, "", "  ")
	out["openclaw.json"] = append(b, '\n')
	return out, err
}

// serverName is the MCP server of a capability for one agent. The agents of a
// group can have one each.
func serverName(sys spec.System, l spec.Local, agent, capability string) string {
	if !slices.Contains(l.Each(), capability) {
		return capability
	}
	return capability + "-" + spec.Member(sys.GroupOf(agent), agent)
}

// takesWork says whether an agent can get work or questions from others, or
// something urgent from a trigger. Its last answer is then not always for the owner.
func takesWork(sys spec.System, agent string) bool {
	is := func(n string) bool { return n == agent || slices.Contains(sys.Groups[n].Members, agent) }
	for k := range sys.Agents {
		if c := sys.Agent(k).Communication; c != nil && k != agent && (slices.ContainsFunc(c.Request, is) || slices.ContainsFunc(c.Delegate, is)) {
			return true
		}
	}
	for _, t := range sys.Triggers {
		if t.Urgent && is(t.Agent) {
			return true
		}
	}
	return false
}

func groups(sys spec.System) obj {
	out := obj{}
	for k, g := range sys.Groups {
		out[k] = list(g.Members)
	}
	return out
}

// events lists what the guard does with the events that a service reports.
func events(sys spec.System) []any {
	out := []any{}
	for _, k := range slices.Sorted(maps.Keys(sys.Triggers)) {
		if t := sys.Triggers[k]; t.Event != nil && !t.Paused {
			out = append(out, obj{"name": k, "agent": t.Agent, "title": t.Title, "message": t.Message, "conversation": t.Conversation, "urgent": t.Urgent,
				"capability": t.Event.Capability, "names": t.Event.Names, "match": t.Event.Match})
		}
	}
	return out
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
		out = append(out, obj{"name": k, "agent": t.Agent, "title": t.Title, "message": t.Message, "urgent": t.Urgent, "paused": t.Paused, "cron": times, "timezone": zone})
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
	case strings.HasSuffix(s.Every, "m"):
		return []string{"*/" + strings.TrimSuffix(s.Every, "m") + " * * * *"}, "UTC"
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
		people := func(names []string, how, reach string) {
			for _, n := range names {
				x := sys.Agent(n)
				if g, ok := sys.Groups[n]; ok {
					fmt.Fprintf(&b, "\n- `%s`, a group of %d agents that are alike: %s %s", n, len(g.Members), how, reach)
					continue
				}
				fmt.Fprintf(&b, "\n- %s (`%s`): %s%s", x.Name, n, how, map[bool]string{true: "", false: " " + x.Description}[x.Description == ""])
			}
		}
		people(c.Send, "tell something with `send_message`.", "All of them get it.")
		people(c.Request, "ask with `ask`.", "The one with the least work gets it.")
		people(c.Delegate, "give work with `hand_over`.", "The one with the least work gets it.")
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
