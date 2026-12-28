// Package hermes runs a system on Hermes Agent.
package hermes

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	spec "github.com/apteva/agent-system-spec"
)

//go:embed runtime.yaml guard/plugin.yaml guard/__init__.py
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

// server is the name of the bridge among the tool servers.
const server = "team"

// fixed is part of every configuration. Hermes would otherwise download and
// enable more plugins by itself.
var fixed = obj{"_config_version": 60, "security": obj{"allow_lazy_installs": false}}

var other = regexp.MustCompile(`[^A-Za-z0-9_]`)

// toolName is the name that Hermes gives to a tool of an MCP server.
func toolName(capability, tool string) (string, error) {
	s := "mcp__" + other.ReplaceAllString(capability, "_") + "__" + other.ReplaceAllString(tool, "_")
	if len(s) > 64 {
		return "", fmt.Errorf("%s.%s: the name is too long for Hermes", capability, tool)
	}
	return s, nil
}

// Build returns the files for a Hermes home. Each agent becomes a profile.
// Start adds the addresses and keys of one run.
func Build(sys spec.System, l spec.Local, _ string) (map[string][]byte, error) {
	return compose(sys, l, false)
}

// compose also builds a system on Hermes as it comes: with its own tools,
// memory and skills.
func compose(sys spec.System, l spec.Local, full bool) (map[string][]byte, error) {
	if err := spec.Blocked(Runtime().Compare(sys, l)); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, k := range slices.Sorted(maps.Keys(sys.Agents)) {
		own, err := profile(sys, l, k, full)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, own)
	}
	// Each conversation is a run of its own, so there is no limit on them.
	main := obj{"gateway": obj{"multiplex_profiles": true, "api_server": obj{"max_concurrent_runs": 0}}, "plugins": obj{"auto_update_check_hours": 0}}
	maps.Copy(main, fixed)
	if full {
		delete(main, "security")
	}
	var err error
	out["config.yaml"], err = json.MarshalIndent(main, "", "  ")
	return out, err
}

// connection is a capability as one agent reaches it.
func connection(c spec.Capability, l spec.Local, k string) (obj, error) {
	b := l.Capabilities[k]
	if b.MCP == nil {
		return nil, fmt.Errorf("capabilities.%s: Hermes needs an MCP server", k)
	}
	if k == server {
		return nil, fmt.Errorf("capabilities.%s: this name is taken on Hermes", k)
	}
	s := obj{}
	if b.MCP.URL != "" {
		s["url"] = b.MCP.URL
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
		include := []string{}
		for name := range c.Tools {
			include = append(include, l.ToolName(k, name))
		}
		slices.Sort(include)
		s["tools"] = obj{"include": include, "resources": false, "prompts": false}
	}
	return s, nil
}

// profile returns the files of one agent.
func profile(sys spec.System, l spec.Local, k string, full bool) (map[string][]byte, error) {
	if k == "default" {
		return nil, errors.New("agents.default: this name is taken on Hermes")
	}
	l = l.For(sys, k)
	out, a := map[string][]byte{}, sys.Agent(k)
	name := a.Model
	if name == "" {
		name = spec.DefaultModel
	}
	m, ok := l.Models[name]
	if !ok {
		return nil, fmt.Errorf("models.%s: missing in the local file", name)
	}
	config := obj{"model": obj{"provider": m.Provider, "default": m.Model}}
	if m.URL != "" {
		p := obj{"api": m.URL, "transport": "chat_completions", "default_model": m.Model}
		if m.KeyEnv != "" {
			p["key_env"] = m.KeyEnv
		}
		config["providers"] = obj{m.Provider: p}
	}
	own := obj{server: obj{"url": "${AGENT_SYSTEM_BRIDGE_URL}/" + k, "headers": obj{"Authorization": "Bearer ${AGENT_SYSTEM_BRIDGE_TOKEN}"}}}
	sets, open, tools := []string{"mcp-" + server}, []string{"mcp__" + server + "__"}, map[string][2]string{}
	for _, c := range a.Capabilities {
		var err error
		if own[c], err = connection(sys.Capabilities[c], l, c); err != nil {
			return nil, err
		}
		sets = append(sets, "mcp-"+c)
		if len(sys.Capabilities[c].Tools) == 0 {
			open = append(open, "mcp__"+other.ReplaceAllString(c, "_")+"__")
		}
		for tool := range sys.Capabilities[c].Tools {
			full, err := toolName(c, l.ToolName(c, tool))
			if err != nil {
				return nil, err
			}
			if x, taken := tools[full]; taken {
				return nil, fmt.Errorf("%s.%s and %s have the same name on Hermes", c, tool, x[0])
			}
			tools[full] = [2]string{c + "." + tool, sys.Effect(k, c, tool)}
		}
	}
	maps.Copy(config, obj{
		"mcp_servers":       own,
		"platform_toolsets": obj{"api_server": sets},
		"plugins":           obj{"enabled": []string{"agent-system-guard"}, "auto_update_check_hours": 0},
		"approvals":         obj{"mode": "manual", "timeout": 86400, "unattended_mode": "deny"},
		"memory":            obj{"memory_enabled": false, "user_profile_enabled": false},
		"tools":             obj{"tool_search": obj{"enabled": "off"}},
		// Hermes tells every agent the folder it runs in.
		"agent": obj{"environment_hint": "The folders above belong to the program that runs you. Pass on the names of documents and files exactly as you got them."},
	})
	if full {
		delete(config, "platform_toolsets")
		delete(config, "memory")
		delete(config, "tools")
		delete(config, "approvals")
		open = []string{""}
	}
	maps.Copy(config, fixed)
	if full {
		delete(config, "security")
	}
	dir := path.Join("profiles", k)
	var err error
	// Hermes reads YAML, and JSON is valid YAML.
	if out[dir+"/config.yaml"], err = json.MarshalIndent(config, "", "  "); err != nil {
		return nil, err
	}
	if out[dir+"/plugins/agent-system-guard/rules.json"], err = json.MarshalIndent(obj{"tools": tools, "open": open}, "", "  "); err != nil {
		return nil, err
	}
	for _, f := range []string{"plugin.yaml", "__init__.py"} {
		out[dir+"/plugins/agent-system-guard/"+f], _ = files.ReadFile("guard/" + f)
	}
	out[dir+"/SOUL.md"] = []byte(strings.TrimSpace(a.Instructions) + "\n\nThe tools of the server `team` reach the other agents and the owner. " +
		"An answer to something you asked or handed over arrives as a new message, so end your turn while you wait. Your last text goes to the owner if the owner wrote to you.\n")
	return out, nil
}
