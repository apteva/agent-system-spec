package conformance

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	spec "github.com/apteva/agent-system-spec"
)

// Every rule that a case covers exists, and every rule is covered or listed as untested.
func TestCasesMatchTheSpecification(t *testing.T) {
	raw, err := os.ReadFile("../SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := Cases()
	if err != nil {
		t.Fatal(err)
	}
	var rules, covered []string
	for _, m := range regexp.MustCompile(`(?m)^- \*\*([A-Z]+-\d+)\*\*`).FindAllStringSubmatch(string(raw), -1) {
		if slices.Contains(rules, m[1]) {
			t.Error("rule appears twice", m[1])
		}
		rules = append(rules, m[1])
	}
	for _, c := range cases {
		if len(c.Scenario.Covers) == 0 || c.Scenario.Description == "" {
			t.Error(c.Name, "needs covers and a description")
		}
		for _, r := range c.Scenario.Covers {
			if !slices.Contains(rules, r) {
				t.Error(c.Name, "covers the unknown rule", r)
			}
			covered = append(covered, r)
		}
	}
	if len(rules) != len(spec.Rules) {
		t.Error("spec.Rules and SPEC.md differ")
	}
	_, untested, _ := strings.Cut(string(raw), "Not tested yet:")
	untested, _, _ = strings.Cut(untested, "\n")
	for _, r := range rules {
		if f, ok := spec.Rules[r]; !ok || f != "" && !slices.Contains(spec.Features, f) {
			t.Error(r, "belongs to no feature")
		}
		if listed := regexp.MustCompile(r + `\b`).MatchString(untested); slices.Contains(covered, r) == listed {
			t.Errorf("%s must be either covered or listed as untested", r)
		}
	}
}
