// Package apteva runs a team on Apteva.
package apteva

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	team "github.com/apteva/agent-system-spec"
)

//go:embed runtime.yaml
var support []byte

// Runtime says what this adapter supports.
func Runtime() team.Runtime {
	r, err := team.ParseRuntime(support)
	if err != nil {
		panic(err)
	}
	return r
}

type obj = map[string]any

// local is the provider for a model with its own address. A connection of this
// provider can name the address of any server with the OpenAI protocol.
const local = "apteva-models"

func slug(capability string) string { return "team-" + strings.ReplaceAll(capability, "_", "-") }

// Build returns system.json, which the page or the API for project systems
// imports, and one integration per MCP server of the local file.
func Build(t team.Team, l team.Local, _ string) (map[string][]byte, error) {
	if err := team.Blocked(Runtime().Compare(t, l)); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	models, bindings, capabilities, agents := obj{}, obj{}, obj{}, obj{}
	for _, k := range slices.Sorted(maps.Keys(t.Capabilities)) {
		b := l.Capabilities[k]
		capabilities[k] = obj{}
		if b.MCP == nil {
			// The name of an installed app or an existing connection.
			bindings[k] = b.Native
			continue
		}
		entry, err := integration(t, l, k)
		if err != nil {
			return nil, err
		}
		if out["integrations/"+slug(k)+".json"], err = json.MarshalIndent(entry, "", "  "); err != nil {
			return nil, err
		}
		bindings[k] = obj{"type": "connection", "name": slug(k), "service": slug(k), "scope": "project"}
	}
	for _, k := range slices.Sorted(maps.Keys(t.Agents)) {
		a := t.Agent(k)
		name := a.Model
		if name == "" {
			name = team.DefaultModel
		}
		m, ok := l.Models[name]
		if !ok {
			return nil, fmt.Errorf("models.%s: missing in the local file", name)
		}
		if m.URL != "" {
			m.Provider = local
		}
		models[name] = obj{"provider": m.Provider, "model": m.Model}
		// The team file says what needs a question, so the agent asks nothing else.
		x := obj{"instructions": a.Instructions, "model": name, "mode": "autonomous"}
		if a.Name != "" {
			x["name"] = a.Name
		}
		if len(a.Capabilities) > 0 {
			x["capabilities"] = a.Capabilities
		}
		if c := a.Communication; c != nil {
			x["communication"] = c
		}
		if a.Budget != nil {
			x["budget"] = a.Budget
		}
		if a.Result != nil {
			x["result"] = a.Result
		}
		permissions := obj{}
		for _, c := range a.Capabilities {
			rules := []obj{}
			for _, tool := range slices.Sorted(maps.Keys(t.Capabilities[c].Tools)) {
				if effect := t.Effect(k, c, tool); effect != "allow" {
					rules = append(rules, obj{"effect": effect, "permission": "tool", "resource": l.ToolName(c, tool)})
				}
			}
			if len(rules) > 0 {
				permissions[c] = obj{"default": "allow", "rules": rules}
			}
		}
		if len(permissions) > 0 {
			x["permissions"] = permissions
		}
		agents[k] = x
	}
	policies := obj{"communication": "deny"}
	if t.Budget != nil {
		policies["budget"] = t.Budget
	}
	system := obj{"apiVersion": "agentsystem/v1alpha1", "kind": "System", "name": t.Name, "agents": agents, "policies": policies,
		"bindings": obj{"models": models, "capabilities": bindings}, "capabilities": capabilities}
	if t.Description != "" {
		system["description"] = t.Description
	}
	if len(t.Triggers) > 0 {
		system["triggers"] = t.Triggers
	}
	var err error
	out["system.json"], err = json.MarshalIndent(system, "", "  ")
	return out, err
}

// integration describes an MCP server as a connection. The rules of a project
// then cover its tools.
func integration(t team.Team, l team.Local, k string) (obj, error) {
	b, c := l.Capabilities[k].MCP, t.Capabilities[k]
	if b.URL == "" {
		return nil, fmt.Errorf("capabilities.%s: Apteva needs an MCP server with a URL", k)
	}
	if len(c.Tools) == 0 {
		return nil, fmt.Errorf("capabilities.%s: list the tools in the team file for Apteva", k)
	}
	auth := obj{"types": []string{"none"}}
	if b.TokenEnv != "" {
		auth = obj{"types": []string{"bearer"}, "headers": obj{"Authorization": "Bearer {{token}}"}, "credential_fields": []obj{{"name": "token", "label": "Token"}}}
	}
	tools := []obj{}
	for _, name := range slices.Sorted(maps.Keys(c.Tools)) {
		x := c.Tools[name]
		var in any = obj{"type": "object", "properties": obj{}}
		if x.Input != nil {
			in = x.Input
		}
		native := l.ToolName(k, name)
		tools = append(tools, obj{"name": native, "description": x.Description, "method": "POST", "path": "", "mcp_tool": native, "input_schema": in})
	}
	return obj{"slug": slug(k), "name": slug(k), "description": c.Description, "categories": []string{"team"}, "base_url": b.URL, "auth": auth, "tools": tools}, nil
}
