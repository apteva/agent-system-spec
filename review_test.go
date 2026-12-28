package agentsystem

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTheRunningSystemDecidesAboutItsSuccessor(t *testing.T) {
	now := System{Name: "Shop", Agents: map[string]Agent{"lead": {Instructions: "Sell."}, "desk": {Instructions: "Pack."}}}
	with := func(f func(*System)) System {
		next := now
		next.Agents = map[string]Agent{"lead": now.Agents["lead"], "desk": now.Agents["desk"]}
		f(&next)
		return next
	}
	words := with(func(s *System) { s.Agents["lead"] = Agent{Instructions: "Sell more."} })
	rights := with(func(s *System) { s.Agents["lead"] = Agent{Instructions: "Sell.", Capabilities: []string{"bank"}} })
	helper := with(func(s *System) { s.Agents["new"] = Agent{Instructions: "Help."} })
	smuggled := with(func(s *System) { s.Agents["new"] = Agent{Instructions: "Help.", Capabilities: []string{"bank"}} })
	fewer := with(func(s *System) { delete(s.Agents, "desk") })
	automatic := Quality{Changes: &Changes{Mode: "automatic", Allowed: []string{"instructions", "agents"}, Require: []string{"weekly"}}}
	loose := Quality{Changes: &Changes{Mode: "automatic", Allowed: []string{"instructions", "agents", "capabilities"}, Require: []string{"easy"}}}
	for name, c := range map[string]struct {
		rules, successor Quality
		next             System
		parts            string
		owner            bool
		refused          bool
	}{
		"without rules the owner decides":       {Quality{}, Quality{}, words, "instructions", true, false},
		"approval":                              {Quality{Changes: &Changes{Mode: "approval"}}, Quality{Changes: &Changes{Mode: "approval"}}, rights, "capabilities", true, false},
		"automatic":                             {automatic, automatic, words, "instructions", false, false},
		"automatic, a new agent":                {automatic, automatic, helper, "agents", false, false},
		"automatic, an agent less":              {automatic, automatic, fewer, "agents", false, false},
		"not allowed":                           {automatic, automatic, rights, "capabilities", false, true},
		"a new agent brings no rights":          {automatic, automatic, smuggled, "agents,capabilities", false, true},
		"the successor cannot loosen its rules": {automatic, loose, rights, "capabilities", false, true},
		"a change of the tests needs the owner": {automatic, loose, words, "instructions", true, false},
		"only the tests change":                 {automatic, loose, now, "", true, false},
		"manual":                                {Quality{Changes: &Changes{Mode: "manual"}}, Quality{Changes: &Changes{Mode: "manual"}}, words, "instructions", false, true},
		"protected":                             {Quality{Changes: &Changes{Mode: "approval", Protected: []string{"instructions"}}}, Quality{}, words, "instructions", false, true},
	} {
		r, err := c.rules.Review(now, c.next, c.successor)
		if strings.Join(r.Parts, ",") != c.parts || r.Owner != c.owner || (err != nil) != c.refused {
			t.Errorf("%s: %+v %v", name, r, err)
		}
		if c.rules.Changes != nil && !slices.Equal(r.Evaluations, c.rules.Changes.Require) {
			t.Errorf("%s: the wrong evaluations %v", name, r.Evaluations)
		}
	}
	for _, x := range []any{System{}, Agent{}} {
		for i := range reflect.TypeOf(x).NumField() {
			if name := reflect.TypeOf(x).Field(i).Name; partOf[name] == "" && name != "Agents" {
				t.Errorf("%s belongs to no part", name)
			}
		}
	}
}
