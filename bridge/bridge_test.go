package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

const file = `
apiVersion: agent-system-spec/v1alpha1
kind: System
name: Test
agents:
  lead:
    instructions: Lead.
    communication: {send: [desk], request: [desk], delegate: [desk]}
  desk:
    instructions: Work.
    communication: {send: [lead], request: [lead]}
    result: {type: object, properties: {n: {type: integer}}, required: [n]}
triggers:
  daily:
    agent: desk
    schedule: {every: day, at: "09:00", timezone: UTC}
    title: Daily
    message: Do the daily work.
`

// host plays the agents. Each turn runs one function.
type host struct {
	mu   sync.Mutex
	turn func(agent, id, text string) (Turn, error)
	seen []string
}

func (h *host) Turn(_ context.Context, at Place, id, text string) (Turn, error) {
	agent := at.Agent
	h.mu.Lock()
	h.seen = append(h.seen, agent+": "+text)
	h.mu.Unlock()
	return h.turn(agent, id, text)
}
func (h *host) count(text string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.seen {
		if strings.Contains(s, text) {
			n++
		}
	}
	return n
}

func start(t *testing.T, h *host, change func(*spec.System), path string) *Bridge {
	t.Helper()
	x, err := spec.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&x)
	}
	b, err := New(x, h, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 300 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never happened: ", what)
}
func id(text string) string {
	_, s, _ := strings.Cut(text, "message_id ")
	return strings.TrimSuffix(s, ".")
}

func TestWorkComesBackOnceAndSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	h := &host{}
	var b *Bridge
	h.turn = func(agent, _, text string) (Turn, error) {
		switch {
		case strings.Contains(text, "Start"):
			_, err := b.call(Place{Agent: "lead"}, "hand_over", input{To: "desk", Title: "Count", Message: "Count the boxes."})
			return Turn{Text: "I handed it over."}, err
		case strings.Contains(text, "finished"):
			return Turn{Text: "There are 7."}, nil
		case strings.Contains(text, "Count the boxes"):
			if _, err := b.call(Place{Agent: "desk"}, "reply", input{MessageID: id(text), Message: "Seven", Data: map[string]any{"n": "x"}}); err == nil {
				t.Error("wrong data was accepted")
			}
			if _, err := b.call(Place{Agent: "lead"}, "reply", input{MessageID: id(text), Message: "Mine", Data: map[string]any{"n": 1.0}}); err == nil {
				t.Error("another agent answered")
			}
			_, err := b.call(Place{Agent: "desk"}, "reply", input{MessageID: id(text), Message: "Seven", Data: map[string]any{"n": 7.0}})
			if err != nil {
				t.Error(err)
			}
			if _, err := b.call(Place{Agent: "desk"}, "reply", input{MessageID: id(text), Message: "Again", Data: map[string]any{"n": 8.0}}); err == nil {
				t.Error("answered twice")
			}
		}
		return Turn{}, nil
	}
	b = start(t, h, nil, path)
	_ = b.SetStopped("desk", true)
	b.Run()
	if err := b.Message("lead", "", "Start"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "work waits", func() bool { w := b.Work(); return len(w) == 1 && w[0].Status == "open" })
	b.Close()
	b = start(t, h, nil, path)
	_ = b.SetStopped("lead", true)
	_ = b.SetStopped("desk", false)
	b.Run()
	eventually(t, "work is done while the lead is stopped", func() bool { return b.Work()[0].Status == "done" })
	_ = b.SetStopped("lead", false)
	eventually(t, "the owner hears it", func() bool {
		return slices.ContainsFunc(b.Said(), func(s Said) bool { return s.Text == "There are 7." })
	})
	if n := h.count("finished"); n != 1 {
		t.Fatal(n, h.seen)
	}
}

func TestCancelledWorkIsNeverDelivered(t *testing.T) {
	h := &host{turn: func(string, string, string) (Turn, error) { return Turn{}, nil }}
	b := start(t, h, nil, filepath.Join(t.TempDir(), "s"))
	_ = b.SetStopped("desk", true)
	b.Run()
	if _, err := b.call(Place{Agent: "lead"}, "hand_over", input{To: "desk", Title: "Secret", Message: "Secret work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.call(Place{Agent: "desk"}, "cancel", input{MessageID: "m1"}); err == nil {
		t.Fatal("the worker cancelled it")
	}
	if _, err := b.call(Place{Agent: "lead"}, "cancel", input{MessageID: "m1"}); err != nil {
		t.Fatal(err)
	}
	_ = b.SetStopped("desk", false)
	_ = b.Message("desk", "", "Ping")
	eventually(t, "the next message", func() bool { return h.count("Ping") == 1 })
	if h.count("Secret") != 0 {
		t.Fatal(h.seen)
	}
}

func TestEndlessTalkAsksTheOwner(t *testing.T) {
	h := &host{}
	var b *Bridge
	h.turn = func(agent, _, _ string) (Turn, error) {
		_, err := b.call(Place{Agent: agent}, "send_message", input{To: map[string]string{"lead": "desk", "desk": "lead"}[agent], Message: "And you?"})
		return Turn{}, err
	}
	b = start(t, h, nil, filepath.Join(t.TempDir(), "s"))
	b.limit = 6
	b.Run()
	_ = b.Message("lead", "", "Say hello")
	asked := func(n int) func() bool {
		return func() bool { s := b.Said(); return len(s) == n && s[n-1].Question && s[n-1].Open }
	}
	eventually(t, "the owner is asked", asked(1))
	time.Sleep(50 * time.Millisecond)
	if n := h.count(""); n != 6 {
		t.Fatal(n)
	}
	if err := b.Reply(spec.Owner, b.Said()[0].ID, "yes"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the owner is asked again", asked(2))
	seen := h.count("")
	if err := b.Reply(spec.Owner, b.Said()[1].ID, "No"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if h.count("") != seen {
		t.Fatal("went on after a no")
	}
}

func TestBudgetHoldsNewWork(t *testing.T) {
	h := &host{turn: func(string, string, string) (Turn, error) { return Turn{Text: "ok", Tokens: 60}, nil }}
	b := start(t, h, func(x *spec.System) { x.Budget = &spec.Budget{Tokens: 100, Period: "day"} }, filepath.Join(t.TempDir(), "s"))
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	b.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	b.Run()
	for i := range 3 {
		_ = b.Message("lead", "", fmt.Sprint("Job ", i))
	}
	eventually(t, "a question", func() bool { return slices.ContainsFunc(b.Said(), func(s Said) bool { return s.Question }) })
	time.Sleep(30 * time.Millisecond)
	if h.count("Job") != 2 {
		t.Fatal(h.seen)
	}
	mu.Lock()
	now = now.AddDate(0, 0, 1)
	mu.Unlock()
	b.poke("lead")
	eventually(t, "a new day", func() bool { return h.count("Job") == 3 })
}

func TestSchedulesCountMissedTimesOnce(t *testing.T) {
	h := &host{turn: func(string, string, string) (Turn, error) { return Turn{}, nil }}
	b := start(t, h, nil, filepath.Join(t.TempDir(), "s"))
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	b.runSchedules()
	if len(b.Work()) != 0 {
		t.Fatal("ran at the start")
	}
	now = now.AddDate(0, 0, 5)
	b.runSchedules()
	b.runSchedules()
	if len(b.Work()) != 1 {
		t.Fatal(b.Work())
	}
	now = now.AddDate(0, 0, 1)
	b.runSchedules() // The earlier work is still open.
	if len(b.Work()) != 1 {
		t.Fatal(b.Work())
	}
	b.s.Messages[0].Status = "done"
	now = now.AddDate(0, 0, 1)
	b.runSchedules()
	if len(b.Work()) != 2 {
		t.Fatal(b.Work())
	}
}

func TestOwnerQuestionsAndReminder(t *testing.T) {
	h := &host{}
	var b *Bridge
	h.turn = func(agent, _, text string) (Turn, error) {
		switch {
		case strings.Contains(text, "Order"):
			_, err := b.call(Place{Agent: "lead"}, "ask", input{To: spec.Owner, Message: "How many?"})
			return Turn{}, err
		case strings.Contains(text, "Twelve"):
			return Turn{Text: "Ordered twelve."}, nil
		case strings.Contains(text, "still open"):
			_, err := b.call(Place{Agent: "desk"}, "reply", input{MessageID: id(text), Message: "Sorry", Failed: true})
			return Turn{}, err
		}
		return Turn{Text: "I forgot to reply."}, nil
	}
	b = start(t, h, nil, filepath.Join(t.TempDir(), "s"))
	b.Run()
	_ = b.Message("lead", "", "Order")
	eventually(t, "a question", func() bool { s := b.Said(); return len(s) > 0 && s[0].Open })
	if err := b.Reply(spec.Owner, b.Said()[0].ID, "Twelve"); err != nil {
		t.Fatal(err)
	}
	if b.Reply(spec.Owner, b.Said()[0].ID, "Again") == nil {
		t.Fatal("answered twice")
	}
	eventually(t, "the order", func() bool { return b.Said()[len(b.Said())-1].Text == "Ordered twelve." })
	_, _ = b.call(Place{Agent: "lead"}, "hand_over", input{To: "desk", Title: "T", Message: "Do it"})
	eventually(t, "failed work", func() bool { return b.Work()[0].Status == "failed" })
	eventually(t, "the lead knows", func() bool { return h.count("could not do") == 1 })
}

func TestFailedTurnRunsAgainWithTheSameID(t *testing.T) {
	var ids []string
	h := &host{}
	h.turn = func(_, id, _ string) (Turn, error) {
		ids = append(ids, id)
		if len(ids) == 1 {
			return Turn{}, errors.New("the runtime is down")
		}
		return Turn{Text: "ok"}, nil
	}
	b := start(t, h, nil, filepath.Join(t.TempDir(), "s"))
	retry = 10 * time.Millisecond
	b.Run()
	_ = b.Message("lead", "", "Hello")
	eventually(t, "a second try", func() bool { return len(b.Said()) == 1 })
	if !slices.Equal(ids, []string{"m1", "m1"}) {
		t.Fatal(ids)
	}
}

func TestToolServerKnowsWhoCalls(t *testing.T) {
	b := start(t, &host{}, nil, filepath.Join(t.TempDir(), "s"))
	post := func(agent, token, body string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, "/"+agent, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if code, _ := post("lead", b.Token("desk"), list); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	_, body := post("desk", b.Token("desk"), list)
	var out struct {
		Result struct{ Tools []struct{ Name string } }
	}
	_ = json.Unmarshal([]byte(body), &out)
	var names []string
	for _, x := range out.Result.Tools {
		names = append(names, x.Name)
	}
	if !slices.Equal(names, []string{"ask", "send_message", "reply", "cancel"}) {
		t.Fatal(names)
	}
	if _, body = post("desk", b.Token("desk"), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hand_over","arguments":{"to":"lead","title":"x","message":"y"}}}`); !strings.Contains(body, "Refused: ") {
		t.Fatal(body)
	}
}

func TestWorkWithoutAnAnswerFails(t *testing.T) {
	for name, err := range map[string]error{"silent": nil, "broken": fmt.Errorf("%w: no credit", ErrFailed)} {
		t.Run(name, func(t *testing.T) {
			h := &host{turn: func(agent, _, _ string) (Turn, error) {
				if agent == "desk" {
					return Turn{Text: "Hm."}, err
				}
				return Turn{}, nil
			}}
			b := start(t, h, nil, filepath.Join(t.TempDir(), "s"))
			b.Run()
			_, _ = b.call(Place{Agent: "lead"}, "hand_over", input{To: "desk", Title: "T", Message: "Do it"})
			eventually(t, "the lead knows", func() bool { return h.count("could not do") == 1 })
			if b.Work()[0].Status != "failed" {
				t.Fatal(b.Work())
			}
		})
	}
}

func TestARemovedAgentIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "bridge.json")
	team := func(desk string) spec.System {
		sys, err := spec.Parse([]byte("apiVersion: agent-system-spec/v1alpha1\nkind: System\nname: T\nagents:\n" + desk))
		if err != nil {
			t.Fatal(err)
		}
		return sys
	}
	b, err := New(team("  lead: {instructions: L., communication: {delegate: [desk]}}\n  desk: {instructions: D.}\n"), nil, file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.call(Place{Agent: "lead"}, "hand_over", input{To: "desk", Title: "Count", Message: "Count it."}); err != nil {
		t.Fatal(err)
	}
	if err := b.Message("desk", "", "Hello."); err != nil {
		t.Fatal(err)
	}
	for range 2 { // The second start has nothing left to tell.
		if b, err = New(team("  lead: {instructions: L.}\n"), nil, file); err != nil {
			t.Fatal(err)
		}
	}
	w := b.Work()
	last := b.s.Messages[len(b.s.Messages)-1]
	if len(w) != 1 || w[0].Status != "failed" || len(b.s.Messages) != 3 || last.To != "lead" || !strings.Contains(last.Text, "desk is no longer part") {
		t.Fatalf("%+v %+v", w, last)
	}
	if said := b.Said(); len(said) != 1 || !strings.Contains(said[0].Text, "Hello.") {
		t.Fatalf("the owner was not told: %+v", said)
	}
}

func TestOnlyMatchingEventsReachAnAgent(t *testing.T) {
	sys, err := spec.Parse([]byte(`apiVersion: agent-system-spec/v1alpha1
kind: System
name: T
agents: {clerk: {instructions: C., capabilities: [archive]}}
capabilities: {archive: {events: {document.created: {}, document.deleted: {}}}}
triggers:
  work: {agent: clerk, event: {capability: archive, names: [document.created], match: {folder: invoices, size: 3}}, title: Check, message: New.}
  note: {agent: clerk, event: {capability: archive, names: [document.deleted]}, message: Gone.}
  off: {agent: clerk, event: {capability: archive, names: [document.created]}, message: Off., paused: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(sys, nil, filepath.Join(t.TempDir(), "bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		name    string
		payload map[string]any
		want    int
	}{
		{"document.created", nil, 0},
		{"document.created", map[string]any{"folder": "invoices"}, 0},
		{"document.created", map[string]any{"folder": "letters", "size": 3}, 0},
		{"document.created", map[string]any{"folder": "invoices", "size": 3, "name": "a.pdf"}, 1},
		{"document.deleted", nil, 2},
	} {
		if err := b.Event(spec.NewEvent{Capability: "archive", Name: x.name, Payload: x.payload}); err != nil || len(b.s.Messages) != x.want {
			t.Fatalf("%s %v: %d messages, %v", x.name, x.payload, len(b.s.Messages), err)
		}
	}
	if m := b.s.Messages[0]; m.Kind != Delegate || m.Title != "Check" || !strings.Contains(m.Text, "a.pdf") {
		t.Fatalf("%+v", m)
	}
	if b.Event(spec.NewEvent{Capability: "archive", Name: "document.moved"}) == nil || b.Event(spec.NewEvent{Capability: "mail", Name: "document.created"}) == nil {
		t.Fatal("an unknown event was accepted")
	}
}
