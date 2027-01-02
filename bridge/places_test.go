package bridge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

const office = `
apiVersion: agent-system-spec/v1alpha1
kind: System
name: Office
people: {operator: {description: Runs the line}, guest: {}}
agents:
  lead:
    instructions: Lead.
    communication: {send: [desk], request: [desk, "@operator"], delegate: [desk]}
    capabilities: [inbox, vault]
    permissions: {vault: {ask: [open], approver: "@operator"}}
    creation: {agents: [client], any_instructions: true, max: 2}
  desk:
    count: 3
    instructions: Work.
    capabilities: [inbox]
    communication: {send: [desk, lead]}
  client: {count: 0, instructions: Look after one client., communication: {send: [lead]}}
capabilities:
  vault: {tools: {open: {}}}
  inbox:
    tools: {read: {}}
    events: {mail: {payload: {type: object, properties: {customer: {type: string}}}}}
triggers:
  mail: {agent: desk, event: {capability: inbox, names: [mail]}, conversation: customer, title: Mail, message: A customer wrote.}
  hint: {agent: desk, event: {capability: inbox, names: [mail]}, message: There is mail.}
  tick: {agent: lead, schedule: {every: 5m}, message: Tick., expires: 10m}
  alarm: {agent: lead, schedule: {every: 1m}, message: Fire., urgent: true}
limits: {agents: 6, depth: 1}
`

// world is a host that keeps what every place saw, and can hold a turn open.
type world struct {
	mu     sync.Mutex
	seen   map[Place][]string
	gate   map[Place]chan Turn // A turn waits here, if there is one.
	grown  []string
	refuse error
	turn   func(at Place, text string) string
}

func (w *world) Turn(ctx context.Context, at Place, _, text string) (Turn, error) {
	w.mu.Lock()
	w.seen[at] = append(w.seen[at], text)
	gate := w.gate[at]
	delete(w.gate, at)
	w.mu.Unlock()
	if gate != nil {
		select {
		case t := <-gate:
			return t, nil
		case <-ctx.Done():
			return Turn{}, ctx.Err()
		}
	}
	if w.turn != nil {
		return Turn{Text: w.turn(at, text)}, nil
	}
	return Turn{Text: "ok"}, nil
}
func (w *world) Interrupt(_ context.Context, at Place, text string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.refuse == nil {
		w.seen[at] = append(w.seen[at], "!"+text)
	}
	return w.refuse
}
func (w *world) Grow(_ context.Context, sys spec.System, name string) error {
	w.grown = append(w.grown, "+"+name)
	return nil
}
func (w *world) Shrink(_ context.Context, sys spec.System, name string) error {
	w.grown = append(w.grown, "-"+name)
	return nil
}
func (w *world) saw(agent, conversation, text string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.seen[Place{agent, conversation}], func(s string) bool { return strings.Contains(s, text) })
}
func (w *world) count(at Place) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.seen[at])
}
func (w *world) hold(at Place) chan Turn {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gate[at] = make(chan Turn)
	return w.gate[at]
}

func open(t *testing.T, path string) (*Bridge, *world) {
	t.Helper()
	sys, err := spec.Parse([]byte(office))
	if err != nil {
		t.Fatal(err)
	}
	native := spec.Binding{Native: map[string]any{"app": "x"}}
	account := spec.Account{Native: map[string]any{"user": 1}}
	if sys, err = sys.Resolve(spec.Local{Capabilities: map[string]spec.Binding{"vault": native, "inbox": native}, People: map[string]spec.Account{"operator": account, "guest": account}}); err != nil {
		t.Fatal(err)
	}
	w := &world{seen: map[Place][]string{}, gate: map[Place]chan Turn{}}
	b, err := New(sys, w, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b, w
}
func mail(customer any) spec.NewEvent {
	return spec.NewEvent{Capability: "inbox", Name: "mail", Payload: map[string]any{"customer": customer}}
}

func TestConversationsStayApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	b, w := open(t, path)
	ann, bob := Place{"lead", "customer=ann"}, Place{"lead", "customer=bob"}
	gate := w.hold(ann)
	b.Run()
	_ = b.Message("lead", ann.Conversation, "Ann writes")
	eventually(t, "Ann is served", func() bool { return w.saw("lead", ann.Conversation, "Ann writes") })
	// Bob does not wait for Ann.
	_ = b.Message("lead", bob.Conversation, "Bob writes")
	eventually(t, "Bob is served", func() bool { return w.saw("lead", bob.Conversation, "Bob writes") })
	if at, err := b.from("lead", b.Session(ann)); err != nil || at != ann {
		t.Fatal(at, err)
	}
	if _, err := b.from("lead", b.Session(bob)); err == nil {
		t.Fatal("a call came from a conversation without a turn")
	}
	if b.Session(ann) == b.Session(bob) || strings.Contains(b.Session(ann), "ann") {
		t.Fatal(b.Session(ann))
	}
	// What Ann's turn starts stays with Ann, also in the next agent and back.
	if _, err := b.call(ann, "hand_over", input{To: "desk", Title: "T", Message: "For Ann"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.call(ann, "ask", input{To: "@operator", Message: "How many?"}); err != nil {
		t.Fatal(err)
	}
	gate <- Turn{}
	desk := func() string { return b.Work()[0].To }
	eventually(t, "the desk", func() bool { return w.saw(desk(), ann.Conversation, "For Ann") })
	q := b.Said()
	i := slices.IndexFunc(q, func(s Said) bool { return s.Question })
	if q[i].Conversation != ann.Conversation || q[i].To != "@operator" {
		t.Fatalf("%+v", q)
	}
	if err := b.Reply("@operator", q[i].ID, "Twelve"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the answer", func() bool { return w.saw("lead", ann.Conversation, "@operator answers your question:\n\nTwelve") })
	w.mu.Lock()
	defer w.mu.Unlock()
	for at, texts := range w.seen {
		for _, x := range texts {
			if at.Conversation != ann.Conversation && (strings.Contains(x, "Ann") || strings.Contains(x, "Twelve")) {
				t.Error(at, x)
			}
		}
	}
	// Another conversation cannot answer or cancel.
	if _, err := b.call(Place{desk(), bob.Conversation}, "reply", input{MessageID: b.Work()[0].ID, Message: "x"}); err == nil {
		t.Error("answered from another conversation")
	}
	if _, err := b.call(bob, "cancel", input{MessageID: b.Work()[0].ID}); err == nil {
		t.Error("cancelled from another conversation")
	}
}

func TestEventsChooseTheConversation(t *testing.T) {
	b, _ := open(t, filepath.Join(t.TempDir(), "s"))
	work := func() (out []string) {
		for _, m := range b.Work() {
			out = append(out, m.To+" "+m.Conversation)
		}
		return out
	}
	for _, c := range []string{"ann", "bob", "ann", "cat", "ann"} {
		if err := b.Event(mail(c)); err != nil {
			t.Fatal(err)
		}
	}
	// Each customer keeps the same agent.
	if got := work(); !slices.Equal(got, []string{"desk-1 customer=ann", "desk-2 customer=bob", "desk-1 customer=ann", "desk-3 customer=cat", "desk-1 customer=ann"}) {
		t.Fatal(got)
	}
	// Without a title, everybody hears it, in the main conversation.
	n := 0
	for _, m := range b.s.Messages {
		if m.Trigger == "hint" && m.Conversation == "" {
			n++
		}
	}
	if n != 15 {
		t.Fatal(n)
	}
	if err := b.Event(mail("")); err == nil || len(b.Work()) != 5 || !strings.Contains(b.Said()[0].Text, "does not say which customer") {
		t.Fatal(err, b.Said())
	}
	e := mail("dan")
	e.Agent = "desk-2"
	if err := b.Event(e); err != nil || work()[5] != "desk-2 customer=dan" || b.s.Messages[len(b.s.Messages)-1].To != "desk-2" {
		t.Fatal(err, work())
	}
}

func TestAGroupIsAllOrOne(t *testing.T) {
	b, _ := open(t, filepath.Join(t.TempDir(), "s"))
	lead := Place{Agent: "lead"}
	if s, err := b.call(Place{Agent: "desk-2"}, "send_message", input{To: "desk", Message: "Hi"}); err != nil || !strings.Contains(s, "desk-1, desk-3") {
		t.Fatal(s, err)
	}
	b.s.Stopped["desk-1"] = true
	for range 3 {
		if _, err := b.call(lead, "hand_over", input{To: "desk", Title: "T", Message: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.call(lead, "hand_over", input{To: "desk-1", Title: "T", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range b.Work() {
		got = append(got, m.To)
	}
	if !slices.Equal(got, []string{"desk-2", "desk-3", "desk-2", "desk-1"}) {
		t.Fatal(got)
	}
}

func TestUrgentGoesFirst(t *testing.T) {
	b, w := open(t, filepath.Join(t.TempDir(), "s"))
	at := Place{Agent: "lead"}
	gate := w.hold(at)
	w.refuse = errors.New("no")
	b.Run()
	_ = b.Message("lead", "", "Tidy up")
	eventually(t, "the first", func() bool { return w.saw("lead", "", "Tidy up") })
	_ = b.Message("lead", "", "Second")
	_ = b.Trigger("alarm")
	time.Sleep(50 * time.Millisecond)
	gate <- Turn{Text: "Tidy."}
	eventually(t, "all", func() bool { return w.saw("lead", "", "Second") })
	w.mu.Lock()
	if x := w.seen[at]; len(x) != 3 || !strings.HasPrefix(x[1], "URGENT") || !strings.Contains(x[1], "Fire.") {
		t.Fatal(x)
	}
	w.mu.Unlock()
}

func TestUrgentReachesAWorkingAgent(t *testing.T) {
	b, w := open(t, filepath.Join(t.TempDir(), "s"))
	at := Place{Agent: "lead"}
	gate := w.hold(at)
	b.Run()
	b.mu.Lock()
	err := b.add(&Message{From: "desk-1", To: "lead", Kind: Delegate, Title: "Report", Text: "Write it"})
	b.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the work", func() bool { return w.saw("lead", "", "Write it") })
	_ = b.Trigger("alarm")
	eventually(t, "the alarm", func() bool { return w.saw("lead", "", "!URGENT") })
	// What the agent sends now is urgent too.
	if _, err := b.call(at, "send_message", input{To: "desk-3", Message: "Get out"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the desk", func() bool {
		return w.saw("desk-3", "", "URGENT. Handle this before anything else, then go on with what you were doing.\n\nMessage from lead")
	})
	gate <- Turn{Text: "Everybody is out."}
	// The first work is still open, so the agent is reminded of it.
	eventually(t, "the reminder", func() bool { return w.saw("lead", "", "still open") })
	if s := b.Said(); len(s) == 0 || s[0].Text != "Everybody is out." {
		t.Fatal(s)
	}
	if n := w.count(at); n != 3 {
		t.Fatal(n)
	}
}

func TestAnUrgentMessageThatWasNotSeenComesAgain(t *testing.T) {
	b, w := open(t, filepath.Join(t.TempDir(), "s"))
	at := Place{Agent: "lead"}
	gate := w.hold(at)
	b.Run()
	_ = b.Message("lead", "", "Tidy up")
	eventually(t, "the first", func() bool { return w.saw("lead", "", "Tidy up") })
	_ = b.Trigger("alarm")
	eventually(t, "the alarm", func() bool { return w.saw("lead", "", "!URGENT") })
	b.mu.Lock()
	missed := b.render(b.find("m2"))
	b.mu.Unlock()
	gate <- Turn{Text: "Tidy.", Missed: missed}
	eventually(t, "it comes again", func() bool { return w.count(at) == 3 })
}

func TestMessagesExpire(t *testing.T) {
	b, w := open(t, filepath.Join(t.TempDir(), "s"))
	now := time.Now()
	var mu sync.Mutex
	b.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	for _, k := range []string{"desk-1", "lead"} {
		_ = b.SetStopped(k, true)
	}
	b.s.Stopped["lead"] = false
	at := Place{"lead", "customer=ann"}
	if _, err := b.call(at, "hand_over", input{To: "desk-1", Title: "T", Message: "Old news", Expires: "1h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.call(at, "send_message", input{To: "desk-1", Message: "Stays"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.call(at, "send_message", input{To: "desk-1", Message: "x", Expires: "soon"}); err == nil {
		t.Fatal("accepted")
	}
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	b.expire()
	b.expire()
	if x := b.Work()[0]; x.Status != "cancelled" {
		t.Fatal(x)
	}
	b.Run()
	_ = b.SetStopped("desk-1", false)
	eventually(t, "the sender knows", func() bool {
		return w.saw("lead", "customer=ann", "desk-1 did not get m1 in time, so it was dropped: T")
	})
	eventually(t, "the other message", func() bool { return w.saw("desk-1", "customer=ann", "Stays") })
	if w.saw("desk-1", "customer=ann", "Old news") {
		t.Fatal("delivered too late")
	}
}

func TestOnlyWhoWasAskedAnswers(t *testing.T) {
	b, _ := open(t, filepath.Join(t.TempDir(), "s"))
	lead := Place{Agent: "lead"}
	if _, err := b.call(lead, "ask", input{To: "@guest", Message: "Who?"}); err == nil {
		t.Fatal("asked somebody who is not on the list")
	}
	if _, err := b.call(Place{Agent: "desk-1"}, "ask", input{To: "@operator", Message: "Who?"}); err == nil {
		t.Fatal("asked without a right")
	}
	for range 2 {
		if _, err := b.call(lead, "ask", input{To: "@operator", Message: "Which line?"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.call(lead, "ask", input{To: spec.Owner, Message: "May I?"}); err != nil {
		t.Fatal(err)
	}
	q := b.Said()
	for _, x := range []struct {
		as string
		q  int
		ok bool
	}{{"@guest", 0, false}, {"@nobody", 0, false}, {"lead", 0, false}, {"@operator", 2, false}, {"@operator", 0, true}, {"@operator", 0, false}, {spec.Owner, 1, true}, {spec.Owner, 2, true}} {
		if err := b.Reply(x.as, q[x.q].ID, "Yes"); (err == nil) != x.ok {
			t.Error(x, err)
		}
	}
}

func TestASimpleScheduleWaitsForItsLastMessage(t *testing.T) {
	b, w := open(t, filepath.Join(t.TempDir(), "s"))
	_ = b.SetStopped("lead", true)
	for range 3 {
		if err := b.Trigger("tick"); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(b.s.Messages); n != 1 {
		t.Fatal(n)
	}
	b.Run()
	_ = b.SetStopped("lead", false)
	eventually(t, "the tick", func() bool { return w.saw("lead", "", "Tick.") })
	eventually(t, "the turn ends", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.s.Messages[0].Delivered })
	_ = b.Trigger("tick")
	if n := len(b.s.Messages); n != 2 {
		t.Fatal(n)
	}
}

func TestAgentsAddAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	b, w := open(t, path)
	b.Run()
	lead := Place{Agent: "lead"}
	try := func(at Place, in input) error { _, err := b.call(at, "add_agent", in); return err }
	for why, x := range map[string]input{
		"another group": {Name: "x", Kind: "desk"}, "a taken name": {Name: "desk-1", Kind: "client"}, "an odd name": {Name: "Acme Inc", Kind: "client"},
		"rights that it does not have": {Name: "x", Instructions: "Spy.", Capabilities: []string{"bank"}}, "no instructions": {Name: "x"}, "more than its name": {Name: "x", Kind: "client", Instructions: "Rule."},
	} {
		if try(lead, x) == nil {
			t.Error("accepted", why)
		}
	}
	if try(Place{Agent: "desk-1"}, input{Name: "x", Kind: "client"}) == nil {
		t.Error("an agent without the right added one")
	}
	if err := errors.Join(try(lead, input{Name: "acme", Kind: "client", About: "Client: Acme."}), try(lead, input{Name: "clerk", Instructions: "Open the vault.", Capabilities: []string{"vault"}})); err != nil {
		t.Fatal(err)
	}
	if try(lead, input{Name: "third", Kind: "client"}) == nil {
		t.Error("more than max")
	}
	sys := b.System()
	if sys.Effect("clerk", "vault", "open") != "ask" || sys.Approver("clerk", "vault") != "@operator" || sys.Effect("clerk", "inbox", "read") != "deny" || sys.Agents["clerk"].Creation != nil {
		t.Error("the new role has other rights than the agent that added it")
	}
	if _, err := b.call(lead, "hand_over", input{To: "clerk", Title: "T", Message: "Look"}); err != nil {
		t.Error(err)
	}
	if _, err := b.call(Place{Agent: "clerk"}, "send_message", input{To: "desk-1", Message: "Hi"}); err == nil {
		t.Error("the new role writes to everybody")
	}
	eventually(t, "it works", func() bool { return w.saw("clerk", "", "Look") })
	b.Close()
	b, w2 := open(t, path) // They are still there after a restart.
	if b.System().GroupOf("acme") != "client" || !strings.Contains(b.System().Agent("acme").Instructions, "Client: Acme.") {
		t.Fatal(b.System().Groups)
	}
	if _, err := b.call(Place{Agent: "desk-1"}, "remove_agent", input{Name: "acme"}); err == nil {
		t.Error("removed by somebody else")
	}
	if _, err := b.call(lead, "remove_agent", input{Name: "desk-1"}); err == nil {
		t.Error("removed an agent of the file")
	}
	_ = b.SetStopped("acme", true)
	_ = b.Message("acme", "", "Hello?")
	if _, err := b.call(lead, "remove_agent", input{Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	if s := b.Said(); !strings.Contains(s[len(s)-1].Text, "acme is no longer part of the system") || !slices.Equal(w2.grown, []string{"-acme"}) || !slices.Equal(w.grown, []string{"+acme", "+clerk"}) {
		t.Fatal(s, w.grown, w2.grown)
	}
	if err := try(lead, input{Name: "acme", Kind: "client"}); err != nil && !strings.Contains(fmt.Sprint(err), "at the same time") {
		t.Fatal(err)
	}
}
