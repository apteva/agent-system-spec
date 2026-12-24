package conformance

import (
	"reflect"
	"testing"

	spec "github.com/apteva/agent-system-spec"
)

func TestReadsWhatWasWritten(t *testing.T) {
	s := &tools{used: map[string]int{}, answers: map[string]map[string][]spec.Answer{"files": {
		"read":  {{From: "write"}, {When: map[string]any{"path": "a.md"}, Returns: "old"}, {Fails: "unknown"}},
		"write": {{Fails: "busy", Times: 1}},
	}}}
	a := func(text string) map[string]any { return map[string]any{"path": "a.md", "content": text} }
	read := func(path string) any {
		out, _ := s.call("files", "read"+Suffix, map[string]any{"path": path})
		return out
	}
	_, failed := s.call("files", "write"+Suffix, a("lost"))
	if failed != "busy" || read("a.md") != "old" {
		t.Fatal(failed, read("a.md"))
	}
	s.call("files", "write"+Suffix, a("one"))
	s.call("files", "write"+Suffix, a("two"))
	if !reflect.DeepEqual(read("a.md"), any(a("two"))) || read("b.md") != nil {
		t.Fatal(read("a.md"), read("b.md"))
	}
}

func TestAnswersFollowWhatHappened(t *testing.T) {
	path := map[string]any{"path": "a.md"}
	s := &tools{used: map[string]int{}, answers: map[string]map[string][]spec.Answer{"files": {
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
