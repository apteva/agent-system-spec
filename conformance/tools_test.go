package conformance

import (
	"testing"

	team "github.com/apteva/agent-system-spec"
)

func TestAnswersFollowWhatHappened(t *testing.T) {
	path := map[string]any{"path": "a.md"}
	s := &tools{used: map[string]int{}, answers: map[string]map[string][]team.Answer{"files": {
		"read":   {{After: "delete", Fails: "gone"}, {When: path, Returns: "text"}, {Fails: "unknown"}},
		"delete": {{Fails: "busy", Times: 1}},
	}}}
	for i, x := range []struct {
		tool   string
		input  map[string]any
		failed string
	}{{"read", path, ""}, {"read", path, ""}, {"read", nil, "unknown"}, {"delete", path, "busy"}, {"read", path, ""}, {"delete", path, ""}, {"read", path, "gone"}} {
		if _, failed := s.call("files", x.tool+Suffix, x.input); failed != x.failed {
			t.Fatal(i, x.tool, failed)
		}
	}
}
