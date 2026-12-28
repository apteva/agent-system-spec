package agentsystem

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// partOf names the part that a field of a system or an agent belongs to, in
// the words of Changes.
var partOf = map[string]string{
	"APIVersion": "metadata", "Kind": "metadata", "Name": "metadata", "ID": "metadata", "Version": "metadata", "Description": "metadata", "Authors": "metadata", "License": "metadata",
	"Parameters": "parameters", "Entry": "agents", "Capabilities": "capabilities", "Templates": "templates", "Skills": "skills", "Triggers": "triggers", "People": "people", "Count": "agents", "Groups": "agents",
	"Budget": "budgets", "Limits": "creation", "Extensions": "extensions", "RequiredExtensions": "extensions",
	"Instructions": "instructions", "Template": "templates", "Model": "models", "Effort": "models", "Permissions": "permissions", "Communication": "communication",
	"Result": "agents", "Creation": "creation",
}

// Review is what has to happen before the change of an agent takes effect.
type Review struct {
	// Parts that differ, in the words of Changes.
	Parts []string `json:"parts"`
	// Owner says that the owner must agree.
	Owner bool `json:"owner"`
	// Evaluations must pass first, as the running system defines them.
	Evaluations []string `json:"evaluations,omitempty"`
}

// Review decides about a change that an agent proposes. The rules are those of
// q, the file of the running system. An error says why only the owner can make
// this change.
func (q Quality) Review(now, next System, successor Quality) (Review, error) {
	var r Review
	parts := map[string]bool{}
	differ(parts, now, next)
	for k, a := range next.Agents {
		old, ok := now.Agents[k]
		if ok {
			differ(parts, old, a)
			continue
		}
		// A new agent must not bring rights that could not be given to an old one.
		parts["agents"] = true
		differ(parts, Agent{}, Agent{Capabilities: a.Capabilities, Permissions: a.Permissions, Communication: a.Communication, Creation: a.Creation, Extensions: a.Extensions})
	}
	for k := range now.Agents {
		if _, ok := next.Agents[k]; !ok {
			parts["agents"] = true
		}
	}
	r.Parts = slices.Sorted(maps.Keys(parts))
	c := Changes{Mode: "approval"}
	if q.Changes != nil {
		c = *q.Changes
	}
	r.Evaluations = c.Require
	if c.Mode == "manual" {
		return r, fmt.Errorf("only the owner changes this system")
	}
	for _, k := range r.Parts {
		if slices.Contains(c.Protected, k) || len(c.Allowed) > 0 && !slices.Contains(c.Allowed, k) {
			return r, fmt.Errorf("only the owner changes %s", k)
		}
	}
	r.Owner = c.Mode != "automatic" || !reflect.DeepEqual(q, successor)
	return r, nil
}

// differ notes the parts of the fields that are not equal. Agents are compared
// one by one elsewhere.
func differ(parts map[string]bool, a, b any) {
	x, y := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := range x.NumField() {
		name := x.Type().Field(i).Name
		if name == "Agents" || x.Field(i).IsZero() && y.Field(i).IsZero() || reflect.DeepEqual(x.Field(i).Interface(), y.Field(i).Interface()) {
			continue
		}
		part, ok := partOf[name]
		if !ok {
			part = strings.ToLower(name)
		}
		parts[part] = true
	}
}
