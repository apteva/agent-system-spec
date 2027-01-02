// Package bridge carries messages and work between agents for runtimes that
// cannot do it themselves. Agents reach it as an MCP server. The runtime only
// has to start a turn.
package bridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

// Turn is what one turn of an agent produced.
type Turn struct {
	Text   string
	Tokens int
	// Missed is what the host took through Interrupt, but the agent did not see.
	Missed string
}

// Place is one conversation of one agent. The empty one is its main
// conversation. Every place has a history of its own.
type Place struct{ Agent, Conversation string }

// ErrFailed says that a turn ran and could not finish. The bridge does not try
// it again. It tries again after every other error.
var ErrFailed = errors.New("the agent could not finish")

// Host is the runtime. Turn runs the agent once and returns when it is done.
// A host that sees the same id again must not run it twice.
//
// Turns in different places may run at the same time. The host keeps the
// history of each place apart.
type Host interface {
	Turn(ctx context.Context, at Place, id, text string) (Turn, error)
}

// Interrupter is a host that can show an agent a text while it works: after its
// current tool call at the latest. An error means that it was not taken.
type Interrupter interface {
	Interrupt(ctx context.Context, at Place, text string) error
}

// Grower is a host that can change the agents while it runs. The system is the
// new one, and name is the agent that was added or removed.
type Grower interface {
	Grow(ctx context.Context, sys spec.System, name string) error
	Shrink(ctx context.Context, sys spec.System, name string) error
}

// Kinds of messages.
const (
	Send     = "send"
	Request  = "request"
	Delegate = "delegate"
	Answer   = "answer"
	Notice   = "notice"

	schedule = "@schedule"
	event    = "@event"
	system   = "@system"
)

// Message is one message, and for a delegation also its work item.
type Message struct {
	ID    string         `json:"id"`
	From  string         `json:"from"`
	To    string         `json:"to"`
	Kind  string         `json:"kind"`
	Title string         `json:"title,omitempty"`
	Text  string         `json:"text"`
	Data  map[string]any `json:"data,omitempty"`
	// Status of a request or delegation: open, working, done, failed, cancelled.
	Status string `json:"status,omitempty"`
	// Result holds the data of finished work.
	Result map[string]any `json:"result,omitempty"`
	// Cause is the message that the sender was working on.
	Cause string `json:"cause,omitempty"`
	// Chain is the first message that led to this one.
	Chain string `json:"chain"`
	// Conversation is where it belongs, such as customer=42.
	Conversation string `json:"conversation,omitempty"`
	Urgent       bool   `json:"urgent,omitempty"`
	// Expires is when it is no longer of use.
	Expires time.Time `json:"expires,omitzero"`
	// During is the message that an urgent one interrupted.
	During string `json:"during,omitempty"`
	// Replies is the message that an answer is for.
	Replies   string `json:"replies,omitempty"`
	Trigger   string `json:"trigger,omitempty"`
	Delivered bool   `json:"delivered,omitempty"`
	Held      bool   `json:"held,omitempty"`
	Reminded  bool   `json:"reminded,omitempty"`
}

func (m *Message) place() Place { return Place{m.To, m.Conversation} }
func (m *Message) open() bool   { return m.Status == "open" || m.Status == "working" }

// Said is something that an agent told or asked a person.
type Said struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	// To is the person: the owner or somebody under people.
	To           string `json:"to"`
	Conversation string `json:"conversation,omitempty"`
	Urgent       bool   `json:"urgent,omitempty"`
	Text         string `json:"text"`
	Question     bool   `json:"question,omitempty"`
	Open         bool   `json:"open,omitempty"`
	// Chain or Period says what goes on after a yes.
	Chain  string `json:"chain,omitempty"`
	Period string `json:"period,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Cause  string `json:"cause,omitempty"`
}

// retry is the pause after a turn that the runtime could not run.
var retry = 5 * time.Second

type state struct {
	Key      string               `json:"key"`
	Next     int                  `json:"next"`
	Messages []*Message           `json:"messages"`
	Said     []*Said              `json:"said"`
	Stopped  map[string]bool      `json:"stopped"`
	Chains   map[string]int       `json:"chains"` // Messages left before the owner is asked.
	Tokens   map[string]int       `json:"tokens"` // By scope and period.
	Extra    map[string]bool      `json:"extra"`  // Periods in which the owner allowed more.
	LastRun  map[string]time.Time `json:"last_run"`
	// Keeper is the agent of a group that has a conversation, by both names.
	Keeper map[string]string `json:"keeper"`
	Added  []Added           `json:"added,omitempty"`
}

// Added is an agent that another one added.
type Added struct {
	Name string `json:"name"`
	By   string `json:"by"`
	// Group is empty for an agent with instructions of its own.
	Group        string   `json:"group,omitempty"`
	About        string   `json:"about,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

func (a Added) to(sys spec.System) (spec.System, error) {
	if a.Group != "" {
		return sys.Add(a.Group, a.Name, a.About)
	}
	return sys.Invent(a.By, a.Name, a.Instructions, a.Capabilities)
}

// Bridge runs the communication of one system.
type Bridge struct {
	system spec.System
	host   Host
	file   string
	now    func() time.Time
	// limit is how many messages one chain may have before the owner is asked.
	limit int

	// grow is held while an agent is added or removed.
	grow sync.Mutex

	mu sync.Mutex
	s  state
	// at holds what each place works on. The last one is the newest.
	at   map[Place][]*Message
	wake map[string]chan struct{}
	off  map[string]context.CancelFunc
	wg   sync.WaitGroup
	ctx  context.Context
	stop context.CancelFunc
}

// New reads the saved state, if there is one.
func New(sys spec.System, host Host, file string) (*Bridge, error) {
	b := &Bridge{system: sys, host: host, file: file, now: time.Now, limit: 50, at: map[Place][]*Message{}, wake: map[string]chan struct{}{}, off: map[string]context.CancelFunc{}}
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &b.s)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if b.s.Key == "" {
		b.s = state{Key: rand.Text(), Stopped: map[string]bool{}, Chains: map[string]int{}, Tokens: map[string]int{}, Extra: map[string]bool{}, LastRun: map[string]time.Time{}}
	}
	if b.s.Keeper == nil {
		b.s.Keeper = map[string]string{}
	}
	added := b.s.Added
	b.s.Added = nil
	for _, a := range added {
		// What was added stays, as long as the system still allows it.
		if err := b.mayAdd(a); err != nil {
			continue
		}
		if next, err := a.to(b.system); err == nil {
			b.system = next
			b.s.Added = append(b.s.Added, a)
		}
	}
	for k := range b.system.Agents {
		b.wake[k] = make(chan struct{}, 1)
	}
	if err := b.dropRemoved(); err != nil {
		return nil, err
	}
	return b, b.save()
}

// System is the system with the agents that were added.
func (b *Bridge) System() spec.System {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.system
}

// dropRemoved ends what waits for agents that the system no longer has, and
// tells whoever sent it.
func (b *Bridge) dropRemoved() error {
	for _, m := range slices.Clone(b.s.Messages) {
		open := m.open()
		if _, ok := b.system.Agents[m.To]; ok || m.Delivered && !open {
			continue
		}
		m.Delivered = true
		if open {
			m.Status = "failed"
		}
		text := fmt.Sprintf("%s is no longer part of the system, so nobody will handle %s: %s", m.To, m.ID, first(m.Title, m.Text))
		if _, ok := b.system.Agents[m.From]; !ok {
			if strings.HasPrefix(m.From, "@") {
				b.say(&Said{Agent: m.To, To: m.From, Conversation: m.Conversation, Text: text})
			}
			continue
		}
		if err := b.add(&Message{From: system, To: m.From, Kind: Notice, Cause: m.Cause, Chain: m.Chain, Conversation: m.Conversation, Text: text}); err != nil {
			return err
		}
	}
	return nil
}

// Token identifies one agent to the bridge.
func (b *Bridge) Token(agent string) string {
	h := hmac.New(sha256.New, []byte(b.s.Key))
	h.Write([]byte(agent))
	return hex.EncodeToString(h.Sum(nil))
}

// Session names the history of a place for the host. It tells nothing about the
// conversation.
func (b *Bridge) Session(at Place) string {
	if at.Conversation == "" {
		return "agent-" + at.Agent
	}
	return "agent-" + at.Agent + "-" + b.Token("session " + at.Agent + " " + at.Conversation)[:24]
}

// say tells or asks a person. The caller saves.
func (b *Bridge) say(s *Said) {
	if !b.person(s.To) {
		s.To = spec.Owner // For example @schedule.
	}
	b.s.Next++
	s.ID = fmt.Sprintf("q%d", b.s.Next)
	b.s.Said = append(b.s.Said, s)
}

func (b *Bridge) person(address string) bool {
	_, ok := b.system.People[strings.TrimPrefix(address, "@")]
	return address == spec.Owner || ok
}

// Run delivers messages until Close.
func (b *Bridge) Run() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx, b.stop = context.WithCancel(context.Background())
	for k := range b.system.Agents {
		b.start(k)
	}
	b.wg.Go(func() {
		for {
			b.runSchedules()
			b.expire()
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	})
}

// start serves one agent. The caller holds the lock.
func (b *Bridge) start(agent string) {
	ctx, cancel := context.WithCancel(b.ctx)
	b.off[agent] = cancel
	wake := b.wake[agent]
	b.wg.Go(func() { b.serve(ctx, agent, wake) })
}

func (b *Bridge) Close() {
	if b.stop != nil {
		b.stop()
		b.wg.Wait()
	}
}

// save writes the state. The caller holds the lock.
func (b *Bridge) save() error {
	raw, err := json.MarshalIndent(b.s, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(b.file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(b.file+".new", b.file)
}

func (b *Bridge) find(id string) *Message {
	i := slices.IndexFunc(b.s.Messages, func(m *Message) bool { return m.ID == id })
	if i < 0 {
		return nil
	}
	return b.s.Messages[i]
}

// poke lets an agent look at its messages. The caller holds the lock.
func (b *Bridge) poke(agent string) {
	select {
	case b.wake[agent] <- struct{}{}:
	default: // It will look anyway, or it is gone.
	}
}

// add stores a message for its recipient.
func (b *Bridge) add(m *Message) error {
	b.s.Next++
	m.ID = fmt.Sprintf("m%d", b.s.Next)
	if m.Chain == "" {
		m.Chain = m.ID
	}
	if m.Kind == Request || m.Kind == Delegate {
		m.Status = "open"
	}
	left, seen := b.s.Chains[m.Chain]
	if !seen {
		left = b.limit
	}
	_, fromAgent := b.system.Agents[m.From]
	if left--; left < 0 && fromAgent {
		m.Held = true
		if left == -1 {
			b.say(&Said{Agent: m.From, To: spec.Owner, Question: true, Open: true, Chain: m.Chain, Conversation: m.Conversation, Text: fmt.Sprintf("The agents have exchanged %d messages about one request. Go on?", b.limit)})
		}
	}
	b.s.Chains[m.Chain] = left
	b.s.Messages = append(b.s.Messages, m)
	if err := b.save(); err != nil {
		return err
	}
	b.poke(m.To)
	return nil
}

// spread returns who gets a message to an address: everybody in a group, or one
// of them. from is left out.
func (b *Bridge) spread(from, to, conversation string, one bool) []string {
	g, ok := b.system.Groups[to]
	if !ok {
		return []string{to}
	}
	members := slices.DeleteFunc(slices.Clone(g.Members), func(k string) bool { return k == from })
	if !one || len(members) == 0 {
		return members
	}
	key := to + " " + conversation
	if k := b.s.Keeper[key]; conversation != "" && slices.Contains(members, k) {
		return []string{k}
	}
	// The one that runs and has the least open work. The one that got work
	// longest ago comes first.
	rank := func(k string) (n [3]int) {
		if b.s.Stopped[k] {
			n[0] = 1
		}
		for i, m := range b.s.Messages {
			if m.To == k && m.Status != "" {
				if n[2] = i + 1; m.open() {
					n[1]++
				}
			}
		}
		return n
	}
	best, least := members[0], rank(members[0])
	for _, k := range members[1:] {
		if n := rank(k); slices.Compare(n[:], least[:]) < 0 {
			best, least = k, n
		}
	}
	if conversation != "" && b.s.Keeper[key] == "" {
		b.s.Keeper[key] = best
	}
	return []string{best}
}

// expire drops what was not delivered in time.
func (b *Bridge) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range slices.Clone(b.s.Messages) {
		if m.Delivered || m.Expires.IsZero() || m.Status == "working" || m.Status == "cancelled" || slices.Contains(b.at[m.place()], m) || b.now().Before(m.Expires) {
			continue
		}
		m.Delivered = true
		if m.Status != "" {
			m.Status = "cancelled"
		}
		text := fmt.Sprintf("%s did not get %s in time, so it was dropped: %s", m.To, m.ID, first(m.Title, m.Text))
		if _, ok := b.system.Agents[m.From]; ok {
			_ = b.add(&Message{From: system, To: m.From, Kind: Notice, Cause: m.Cause, Chain: m.Chain, Conversation: m.Conversation, Urgent: m.Urgent, Text: text})
		} else if b.person(m.From) {
			b.say(&Said{Agent: m.To, To: m.From, Conversation: m.Conversation, Text: text})
		}
		_ = b.save()
	}
}

// Message delivers a message that somebody wrote to an agent. Without a
// conversation it comes from the owner.
func (b *Bridge) Message(agent, conversation, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.system.Agents[agent]; !ok {
		return fmt.Errorf("unknown agent %q", agent)
	}
	return b.add(&Message{From: spec.Owner, To: agent, Kind: Send, Text: text, Conversation: conversation})
}

// Reply answers a question. Only the person who was asked and the owner can.
func (b *Bridge) Reply(as, question, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.s.Said, func(s *Said) bool { return s.ID == question && s.Open })
	if i < 0 {
		return fmt.Errorf("no open question %q", question)
	}
	q := b.s.Said[i]
	if !b.person(as) || as != spec.Owner && as != q.To {
		return fmt.Errorf("%s was not asked this", as)
	}
	q.Open = false
	yes := slices.Contains([]string{"yes", "y", "ok", "continue", "go on"}, strings.ToLower(strings.Trim(strings.TrimSpace(text), ".!")))
	switch {
	case q.Chain != "":
		for _, m := range b.s.Messages {
			if m.Chain == q.Chain && m.Held {
				m.Held = false
				if !yes {
					m.Delivered = true
					if m.Status != "" {
						m.Status = "cancelled"
					}
				}
				b.poke(m.To)
			}
		}
		if yes {
			b.s.Chains[q.Chain] = b.limit
		}
		return b.save()
	case q.Period != "":
		b.s.Extra[q.Period] = yes
		for k := range b.system.Agents {
			b.poke(k)
		}
		return b.save()
	}
	c := b.find(q.Cause)
	m := &Message{From: as, To: q.Agent, Kind: Answer, Text: text, Cause: q.Cause, Conversation: q.Conversation, Urgent: q.Urgent}
	if c != nil {
		m.Chain = c.Chain
	}
	return b.add(m)
}

// SetStopped switches one agent off or on.
func (b *Bridge) SetStopped(agent string, stopped bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.system.Agents[agent]; !ok {
		return fmt.Errorf("unknown agent %q", agent)
	}
	b.s.Stopped[agent] = stopped
	b.poke(agent)
	return b.save()
}

// Said lists what people were told and asked.
func (b *Bridge) Said() []Said {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Said
	for _, s := range b.s.Said {
		out = append(out, *s)
	}
	return out
}

// Work lists the delegations, oldest first.
func (b *Bridge) Work() []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Message
	for _, m := range b.s.Messages {
		if m.Kind == Delegate {
			out = append(out, *m)
		}
	}
	return out
}

// Trigger runs a schedule now. It does nothing while the message or the work of
// an earlier run waits.
func (b *Bridge) Trigger(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.trigger(name)
}
func (b *Bridge) trigger(name string) error {
	x, ok := b.system.Triggers[name]
	if !ok {
		return fmt.Errorf("unknown trigger %q", name)
	}
	return b.fire(name, x, x.Message, schedule, "", b.spread("", x.Agent, "", x.Title != ""))
}

// fire sends the message of a trigger.
func (b *Bridge) fire(name string, x spec.Trigger, text, from, conversation string, to []string) error {
	for _, k := range to {
		if from == schedule && slices.ContainsFunc(b.s.Messages, func(m *Message) bool {
			return m.Trigger == name && (m.open() || m.To == k && !m.Delivered && m.Status == "" && !slices.Contains(b.at[m.place()], m))
		}) {
			continue
		}
		m := &Message{From: from, To: k, Kind: Send, Text: text, Trigger: name, Conversation: conversation, Urgent: x.Urgent}
		if x.Title != "" {
			m.Kind, m.Title = Delegate, x.Title
		}
		if x.Expires != "" {
			d, err := spec.Duration(x.Expires)
			if err != nil {
				return err
			}
			m.Expires = b.now().Add(d)
		}
		if err := b.add(m); err != nil {
			return err
		}
	}
	return nil
}

// Event tells the bridge that something happened outside. Only triggers that
// list the name react, and only if all their match values are in the payload.
func (b *Bridge) Event(e spec.NewEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.system.Capabilities[e.Capability].Events[e.Name]; !ok {
		return fmt.Errorf("the capability %q has no event %q", e.Capability, e.Name)
	}
	raw, err := json.Marshal(e.Payload)
	if err != nil {
		return err
	}
	var problems []error
	for _, k := range slices.Sorted(maps.Keys(b.system.Triggers)) {
		x := b.system.Triggers[k]
		if x.Event == nil || x.Paused || x.Event.Capability != e.Capability || !slices.Contains(x.Event.Names, e.Name) || !matches(e.Payload, x.Event.Match) {
			continue
		}
		conversation, err := spec.Conversation(x.Conversation, e.Payload)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", k, err))
			b.say(&Said{Agent: x.Agent, To: spec.Owner, Text: fmt.Sprintf("An event %s was not used: %v. %s", e.Name, err, raw)})
			continue
		}
		var to []string
		if members := b.system.Groups[x.Agent].Members; e.Agent == "" || members == nil {
			if e.Agent != "" && b.system.GroupOf(x.Agent) != "" && e.Agent != x.Agent {
				continue // It comes from the connection of another one.
			}
			to = b.spread("", x.Agent, conversation, x.Title != "")
		} else if slices.Contains(members, e.Agent) {
			to = []string{e.Agent}
		}
		if err := b.fire(k, x, strings.TrimSpace(fmt.Sprintf("%s\n\n%s: %s", x.Message, e.Name, raw)), event, conversation, to); err != nil {
			return err
		}
	}
	return errors.Join(append(problems, b.save())...)
}

func matches(have, want map[string]any) bool {
	for k, v := range want {
		x, ok := have[k]
		a, _ := json.Marshal(x)
		c, _ := json.Marshal(v)
		if !ok || !bytes.Equal(a, c) {
			return false
		}
	}
	return true
}

// runSchedules runs what is due. Times that passed while the bridge was off
// count once.
func (b *Bridge) runSchedules() {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, k := range slices.Sorted(maps.Keys(b.system.Triggers)) {
		x := b.system.Triggers[k]
		if x.Schedule == nil {
			continue
		}
		last, ok := b.s.LastRun[k]
		if !ok {
			b.s.LastRun[k] = now
			_ = b.save()
			continue
		}
		next := x.Schedule.Next(last)
		if x.Paused || next.IsZero() || next.After(now) {
			continue
		}
		b.s.LastRun[k] = now
		_ = b.trigger(k)
	}
}

// spent returns the scopes whose budget is used up, asking the owner once.
func (b *Bridge) spent(agent string) bool {
	over := false
	check := func(scope string, budget *spec.Budget) {
		if budget == nil || budget.Tokens == 0 {
			return
		}
		period := b.period(scope, budget)
		if b.s.Tokens[period] < budget.Tokens || b.s.Extra[period] {
			return
		}
		over = true
		if _, asked := b.s.Extra[period]; !asked {
			b.s.Extra[period] = false
			b.say(&Said{Agent: agent, To: spec.Owner, Question: true, Open: true, Period: period, Scope: scope,
				Text: fmt.Sprintf("The budget of %d tokens per %s is used up. Allow more until the next %s?", budget.Tokens, budget.Period, budget.Period)})
			_ = b.save()
		}
	}
	for scope, budget := range b.budgets(agent) {
		check(scope, budget)
	}
	return over
}

// budgets lists what pays for an agent. An agent with a new role spends the
// budget of the one that added it.
func (b *Bridge) budgets(agent string) map[string]*spec.Budget {
	out := map[string]*spec.Budget{"": b.system.Budget, agent: b.system.Agents[agent].Budget}
	for i := 0; i <= len(b.s.Added); i++ {
		j := slices.IndexFunc(b.s.Added, func(a Added) bool { return a.Name == agent && a.Group == "" })
		if j < 0 {
			break
		}
		agent = b.s.Added[j].By
		out[agent] = b.system.Agents[agent].Budget
	}
	return out
}

func (b *Bridge) period(scope string, budget *spec.Budget) string {
	layout := "2006-01-02"
	if budget.Period == "month" {
		layout = "2006-01"
	}
	return scope + "/" + b.now().UTC().Format(layout)
}

// job is a message that a place starts to work on.
type job struct {
	at   Place
	m    *Message
	text string
}

// due picks for every free place of an agent the message that comes next:
// urgent ones first, then the oldest. busy holds urgent messages for places
// that work on something else.
func (b *Bridge) due(agent string) (free, busy []job) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// The owner hears about a used budget at once, not with the next message.
	if b.s.Stopped[agent] || b.spent(agent) {
		return nil, nil
	}
	var wait []*Message
	for _, m := range b.s.Messages {
		if m.To == agent && !m.Delivered && !m.Held && m.Status != "cancelled" && !slices.Contains(b.at[m.place()], m) && (m.Expires.IsZero() || m.Status == "working" || b.now().Before(m.Expires)) {
			wait = append(wait, m)
		}
	}
	slices.SortStableFunc(wait, func(x, y *Message) int {
		switch {
		case x.Urgent == y.Urgent:
			return 0
		case x.Urgent:
			return -1
		}
		return 1
	})
	for _, m := range wait {
		at := m.place()
		j := job{at, m, b.render(m)}
		if m.During != "" {
			j.text = "You may have got this before, when the system was stopped. If you have handled it, do nothing.\n\n" + j.text
		}
		if len(b.at[at]) > 0 {
			if m.Urgent {
				busy = append(busy, j)
			}
			continue
		}
		b.begin(m)
		free = append(free, j)
	}
	if len(free) > 0 {
		_ = b.save()
	}
	return free, busy
}

// begin notes that a place works on a message.
func (b *Bridge) begin(m *Message) {
	if m.Status == "open" {
		m.Status = "working"
	}
	b.at[m.place()] = append(b.at[m.place()], m)
}

// topic is the message that a turn is really about: an answer continues the
// message during which the agent asked.
func (b *Bridge) topic(m *Message) *Message {
	start := m
	for m.Kind == Answer || m.Kind == Notice {
		cause := m.Cause
		if q := b.find(m.Replies); q != nil {
			cause = q.Cause
		}
		c := b.find(cause)
		if c == nil {
			return start
		}
		m = c
	}
	return m
}

// topics lists what the turn of a place is about: the newest message last, and
// for an urgent one also what it interrupted.
func (b *Bridge) topics(at Place) (out []*Message) {
	for _, m := range b.at[at] {
		t := b.topic(m)
		for x := t; x != nil; x = b.find(x.During) {
			if !slices.Contains(out, x) {
				out = slices.Insert(out, max(0, len(out)-1), x)
			}
		}
		out = append(slices.DeleteFunc(out, func(x *Message) bool { return x == t }), t)
	}
	return out
}

func (b *Bridge) serve(ctx context.Context, agent string, wake chan struct{}) {
	for {
		free, busy := b.due(agent)
		for _, j := range free {
			b.wg.Go(func() { b.work(ctx, j) })
		}
		if h, ok := b.host.(Interrupter); ok {
			for _, j := range busy {
				b.interrupt(ctx, h, j)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(b.pause(busy)): // A new budget period may have begun.
		}
	}
}

func (b *Bridge) pause(busy []job) time.Duration {
	if len(busy) > 0 {
		return time.Second
	}
	return 30 * time.Second
}

// interrupt shows an urgent message to an agent that works. If the host does
// not take it, the message comes next.
func (b *Bridge) interrupt(ctx context.Context, h Interrupter, j job) {
	b.mu.Lock()
	during := b.at[j.at]
	if len(during) == 0 || j.m.Delivered || j.m.Status == "cancelled" {
		b.poke(j.at.Agent)
		b.mu.Unlock()
		return
	}
	// It counts from now on, because the agent may answer at once.
	j.m.During = b.topic(during[len(during)-1]).ID
	b.begin(j.m)
	err := b.save()
	b.mu.Unlock()
	if err == nil {
		err = h.Interrupt(ctx, j.at, j.text)
	}
	if err == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.back(j.m)
	_ = b.save()
}

// back lets a message wait again that the agent did not see.
func (b *Bridge) back(m *Message) {
	at := m.place()
	b.at[at] = slices.DeleteFunc(b.at[at], func(x *Message) bool { return x == m })
	m.During = ""
	if m.Status == "working" {
		m.Status = "open"
	}
}

// work runs one turn.
func (b *Bridge) work(ctx context.Context, j job) {
	turn, err := b.host.Turn(ctx, j.at, j.m.ID, j.text)
	if err != nil && !errors.Is(err, ErrFailed) {
		// The message stays. The host decides by its id whether it ran.
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.at, j.at)
		b.poke(j.at.Agent)
		return
	}
	if ctx.Err() != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.at, j.at)
		return
	}
	b.finish(j.at, turn, err)
}

// finish records a turn.
func (b *Bridge) finish(at Place, turn Turn, failed error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	agent := at.Agent
	for _, m := range slices.Clone(b.at[at])[1:] {
		if turn.Missed != "" && strings.Contains(turn.Missed, b.render(m)) || failed != nil {
			b.back(m)
		}
	}
	topics := b.topics(at)
	for _, m := range b.at[at] {
		m.Delivered = true
	}
	delete(b.at, at)
	defer b.poke(agent)
	for scope, budget := range b.budgets(agent) {
		if budget != nil {
			b.s.Tokens[b.period(scope, budget)] += turn.Tokens
		}
	}
	text := strings.TrimSpace(turn.Text)
	about := func(id string) bool { return slices.ContainsFunc(topics, func(t *Message) bool { return t.ID == id }) }
	waits := slices.ContainsFunc(b.s.Messages, func(x *Message) bool { return x.From == agent && about(x.Cause) && x.open() }) ||
		slices.ContainsFunc(b.s.Said, func(s *Said) bool { return s.Agent == agent && s.Open && about(s.Cause) })
	if failed != nil {
		text = "I could not finish: " + failed.Error()
	}
	told := map[string]bool{}
	tell := func(to, text string) {
		if text != "" && !told[to] {
			told[to] = true
			b.say(&Said{Agent: agent, To: to, Text: text, Conversation: at.Conversation})
		}
	}
	for _, topic := range topics {
		open := topic.Status == "working" && !waits
		switch {
		case open && (failed != nil || topic.Reminded):
			text := text
			if failed == nil {
				text = "The work ended without an answer."
			}
			topic.Status = "failed"
			if strings.HasPrefix(topic.From, "@") {
				tell(topic.From, text)
				break
			}
			_ = b.add(&Message{From: agent, To: topic.From, Kind: Answer, Text: text, Replies: topic.ID, Chain: topic.Chain, Conversation: topic.Conversation, Urgent: topic.Urgent})
		case b.person(topic.From) || (topic.From == schedule || topic.From == event) && topic.Kind == Send:
			tell(topic.From, text)
		case open:
			topic.Reminded = true
			_ = b.add(&Message{From: system, To: agent, Kind: Notice, Cause: topic.ID, Chain: topic.Chain, Conversation: topic.Conversation, Urgent: topic.Urgent,
				Text: fmt.Sprintf("You ended your turn, but %s is still open. Use the tool `reply` with message_id %s.", topic.ID, topic.ID)})
		}
	}
	_ = b.save()
}

// render is what the agent reads.
func (b *Bridge) render(m *Message) string {
	if m.Urgent && m.Kind != Answer {
		return "URGENT. Handle this before anything else, then go on with what you were doing.\n\n" + b.plain(m)
	}
	return b.plain(m)
}
func (b *Bridge) plain(m *Message) string {
	switch {
	case m.Kind == Answer && m.From == spec.Owner:
		return "The owner answers your question:\n\n" + m.Text
	case m.Kind == Answer && b.person(m.From):
		return m.From + " answers your question:\n\n" + m.Text
	case m.Kind == Answer:
		q, status := b.find(m.Replies), "answered"
		if q == nil {
			return m.From + " answers: " + m.Text
		}
		if q.Kind == Delegate {
			status = "finished"
		}
		if q.Status == "failed" {
			status = "could not do"
		}
		s := fmt.Sprintf("%s %s %s: %s\n\n%s", m.From, status, q.ID, first(q.Title, q.Text), m.Text)
		if len(m.Data) > 0 {
			raw, _ := json.Marshal(m.Data)
			s += "\n\nData: " + string(raw)
		}
		return s
	case m.Kind == Notice || m.From == spec.Owner:
		return m.Text
	case m.Status == "":
		return fmt.Sprintf("Message from %s. It needs no answer.\n\n%s", strings.TrimPrefix(m.From, "@"), m.Text)
	}
	what := "asks you"
	if m.Kind == Delegate {
		what = "gives you work: " + m.Title
	}
	return fmt.Sprintf("%s %s\n\n%s\n\nAnswer with the tool `reply` and message_id %s.", strings.TrimPrefix(m.From, "@"), what, m.Text, m.ID)
}

func first(a, b string) string {
	if a == "" {
		a = b
	}
	if r := []rune(a); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return a
}
