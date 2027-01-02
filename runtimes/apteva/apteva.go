// Package apteva runs a system on Apteva.
package apteva

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	spec "github.com/apteva/agent-system-spec"
)

//go:embed runtime.yaml
var support []byte

// Runtime says what this adapter supports.
func Runtime() spec.Runtime {
	r, err := spec.ParseRuntime(support)
	if err != nil {
		panic(err)
	}
	return r
}

type obj = map[string]any

// local is the provider for a model with its own address. A connection of this
// provider can name the address of any server with the OpenAI protocol.
const local = "apteva-models"

// each stands for one agent of a group in the name of its own connection.
const each = "{{member}}"

func slug(capability string) string { return "team-" + strings.ReplaceAll(capability, "_", "-") }

// Build returns system.json, which the page or the API for project systems
// imports, and one integration per MCP server of the local file.
func Build(sys spec.System, l spec.Local, _ string) (map[string][]byte, error) {
	return compose(sys, l, false)
}

// compose also builds a system with the memory that the page for new agents
// switches on. Apteva gives an agent its other own tools in any case.
func compose(sys spec.System, l spec.Local, full bool) (map[string][]byte, error) {
	if err := spec.Blocked(Runtime().Compare(sys, l)); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	models, bindings, capabilities, agents := obj{}, obj{}, obj{}, obj{}
	for _, k := range slices.Sorted(maps.Keys(sys.Capabilities)) {
		b := l.Capabilities[k]
		capabilities[k] = obj{}
		if b.MCP == nil {
			// The name of an installed app or an existing connection.
			bindings[k] = b.Native
			continue
		}
		entry, err := integration(sys, l, k)
		if err != nil {
			return nil, err
		}
		if out["integrations/"+slug(k)+".json"], err = json.MarshalIndent(entry, "", "  "); err != nil {
			return nil, err
		}
		name := slug(k)
		if slices.Contains(l.Each(), k) {
			name += "-" + each
		}
		bindings[k] = obj{"type": "connection", "name": name, "service": slug(k), "scope": "project"}
	}
	// describe is an agent, or what all agents of a group are.
	describe := func(k string) (obj, error) {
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
			m.Provider = local
		}
		models[name] = obj{"provider": m.Provider, "model": m.Model}
		// The agent system file says what needs a question, so the agent asks nothing else.
		x := obj{"instructions": a.Instructions, "model": name, "mode": "autonomous"}
		if a.Name != "" && a.Name != k {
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
		if c := a.Creation; c != nil {
			x["creation"] = obj{"max_children": c.Max, "agents": c.Agents, "any_instructions": c.AnyInstructions}
		}
		if full {
			x["memory"] = "notes+flush"
		}
		permissions := obj{}
		for _, c := range a.Capabilities {
			rules := []obj{}
			for _, tool := range slices.Sorted(maps.Keys(sys.Capabilities[c].Tools)) {
				if effect := sys.Effect(k, c, tool); effect != "allow" {
					rules = append(rules, obj{"effect": effect, "permission": "tool", "resource": l.ToolName(c, tool)})
				}
			}
			if len(rules) > 0 {
				p := obj{"default": "allow", "rules": rules}
				if who := a.Permissions[c].Approver; who != "" && who != spec.Owner {
					p["approver"] = who
				}
				permissions[c] = p
			}
		}
		if len(permissions) > 0 {
			x["permissions"] = permissions
		}
		return x, nil
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Agents)) {
		if g := sys.GroupOf(k); g != "" && sys.Agents[k].Instructions == member(sys, g, k) {
			continue // The entry of the group says it all.
		}
		x, err := describe(k)
		if err != nil {
			return nil, err
		}
		agents[k] = x
	}
	for _, k := range slices.Sorted(maps.Keys(sys.Groups)) {
		x, err := describe(k)
		if err != nil {
			return nil, err
		}
		x["count"] = len(sys.Groups[k].Members)
		agents[k] = x
	}
	policies := obj{"communication": "deny"}
	if sys.Limits != nil {
		if sys.Limits.Agents > 0 {
			policies["max_agents"] = sys.Limits.Agents
		}
		if sys.Limits.Depth > 0 {
			policies["max_creation_depth"] = sys.Limits.Depth
		}
	}
	if sys.Budget != nil {
		policies["budget"] = sys.Budget
	}
	// Apteva has an older format of its own with a similar name.
	system := obj{"apiVersion": "agentsystem/v1alpha1", "kind": "System", "name": sys.Name, "agents": agents, "policies": policies,
		"bindings": obj{"models": models, "capabilities": bindings}, "capabilities": capabilities}
	if sys.Description != "" {
		system["description"] = sys.Description
	}
	if len(sys.Triggers) > 0 {
		triggers := obj{}
		for k, t := range sys.Triggers {
			x := obj{}
			raw, _ := json.Marshal(t)
			_ = json.Unmarshal(raw, &x)
			if e := t.Event; e != nil {
				delete(x, "event")
				x["capability"], x["events"] = e.Capability, e.Names
				if len(e.Match) > 0 {
					x["match"] = e.Match
				}
			}
			triggers[k] = x
		}
		system["triggers"] = triggers
	}
	if len(sys.People) > 0 {
		people, accounts := obj{}, obj{}
		for k, p := range sys.People {
			email, _ := l.People[k].Native["email"].(string)
			if email == "" {
				return nil, fmt.Errorf("people.%s: give the email of an account in native.email", k)
			}
			people[k], accounts[k] = obj{"description": p.Description}, obj{"email": email}
		}
		system["people"], system["bindings"].(obj)["people"] = people, accounts
	}
	var err error
	out["system.json"], err = json.MarshalIndent(system, "", "  ")
	return out, err
}

// member is what Apteva tells one agent of a group.
func member(sys spec.System, group, name string) string {
	return strings.TrimSpace(sys.Agent(group).Instructions) + "\n\nYou are " + name + ", one of the agents called " + group + "."
}

// integration describes an MCP server as a connection. The rules of a project
// then cover its tools.
func integration(sys spec.System, l spec.Local, k string) (obj, error) {
	b, c := l.Capabilities[k].MCP, sys.Capabilities[k]
	if b.URL == "" {
		return nil, fmt.Errorf("capabilities.%s: Apteva needs an MCP server with a URL", k)
	}
	if len(c.Tools) == 0 {
		return nil, fmt.Errorf("capabilities.%s: list the tools in the agent system file for Apteva", k)
	}
	auth, base, fields := obj{"types": []string{"none"}}, b.URL, []obj{}
	if slices.Contains(l.Each(), k) {
		// The connection of each agent names the address of its own server.
		auth, base = obj{"types": []string{"api_key"}}, "{{base_url}}"
		fields = append(fields, obj{"name": "base_url", "label": "Address"})
	}
	if b.TokenEnv != "" {
		auth = obj{"types": []string{"bearer"}, "headers": obj{"Authorization": "Bearer {{token}}"}}
		fields = append(fields, obj{"name": "token", "label": "Token"})
	}
	if len(fields) > 0 {
		auth["credential_fields"] = fields
	}
	tools := []obj{}
	for _, name := range slices.Sorted(maps.Keys(c.Tools)) {
		x := c.Tools[name]
		// Without inputs in the file, the server of the tool decides about them.
		var in any = obj{"type": "object", "properties": obj{}, "additionalProperties": true}
		if x.Input != nil {
			in = x.Input
		}
		native := l.ToolName(k, name)
		tools = append(tools, obj{"name": native, "description": x.Description, "method": "POST", "path": "", "mcp_tool": native, "input_schema": in})
	}
	return obj{"slug": slug(k), "name": slug(k), "description": c.Description, "categories": []string{"team"}, "base_url": base, "auth": auth, "tools": tools}, nil
}
