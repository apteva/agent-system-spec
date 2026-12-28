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
}

// ErrFailed says that a turn ran and could not finish. The bridge does not try
// it again. It tries again after every other error.
var ErrFailed = errors.New("the agent could not finish")

// Host is the runtime. Turn runs the agent once and returns when it is done.
// A host that sees the same id again must not run it twice.
type Host interface {
	Turn(ctx context.Context, agent, id, text string) (Turn, error)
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
	// Replies is the message that an answer is for.
	Replies   string `json:"replies,omitempty"`
	Trigger   string `json:"trigger,omitempty"`
	Delivered bool   `json:"delivered,omitempty"`
	Held      bool   `json:"held,omitempty"`
	Reminded  bool   `json:"reminded,omitempty"`
}

// Said is something that an agent told or asked the owner.
type Said struct {
	Agent    string `json:"agent"`
	Text     string `json:"text"`
	Question bool   `json:"question,omitempty"`
	Open     bool   `json:"open,omitempty"`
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
}

// Bridge runs the communication of one system.
type Bridge struct {
	system spec.System
	host   Host
	file   string
	now    func() time.Time
	// limit is how many messages one chain may have before the owner is asked.
	limit int

	mu      sync.Mutex
	s       state
	current map[string]*Message // The message that each agent works on.
	wake    map[string]chan struct{}
	wg      sync.WaitGroup
	stop    context.CancelFunc
}

// New reads the saved state, if there is one.
func New(sys spec.System, host Host, file string) (*Bridge, error) {
	b := &Bridge{system: sys, host: host, file: file, now: time.Now, limit: 50, current: map[string]*Message{}, wake: map[string]chan struct{}{}}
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
	for k := range sys.Agents {
		b.wake[k] = make(chan struct{}, 1)
	}
	if err := b.dropRemoved(); err != nil {
		return nil, err
	}
	return b, b.save()
}

// dropRemoved ends what waits for agents that the system no longer has, and
// tells whoever sent it.
func (b *Bridge) dropRemoved() error {
	for _, m := range slices.Clone(b.s.Messages) {
		open := m.Status == "open" || m.Status == "working"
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
				b.s.Said = append(b.s.Said, &Said{Agent: m.To, Text: text})
			}
			continue
		}
		if err := b.add(&Message{From: system, To: m.From, Kind: Notice, Cause: m.Cause, Chain: m.Chain, Text: text}); err != nil {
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

// Run delivers messages until Close.
func (b *Bridge) Run() {
	ctx, cancel := context.WithCancel(context.Background())
	b.stop = cancel
	for k := range b.system.Agents {
		b.wg.Add(1)
		go func() { defer b.wg.Done(); b.serve(ctx, k) }()
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		for {
			b.runSchedules()
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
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

func (b *Bridge) poke(agent string) {
	select {
	case b.wake[agent] <- struct{}{}:
	default:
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
			b.s.Said = append(b.s.Said, &Said{Agent: m.From, Question: true, Open: true, Chain: m.Chain, Text: fmt.Sprintf("The agents have exchanged %d messages about one request. Go on?", b.limit)})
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

// Message delivers a message of the owner.
func (b *Bridge) Message(agent, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.system.Agents[agent]; !ok {
		return fmt.Errorf("unknown agent %q", agent)
	}
	return b.add(&Message{From: spec.Owner, To: agent, Kind: Send, Text: text})
}

// Reply answers the oldest open question of an agent.
func (b *Bridge) Reply(agent, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.s.Said, func(s *Said) bool { return s.Agent == agent && s.Open })
	if i < 0 {
		return fmt.Errorf("%s asked nothing", agent)
	}
	q := b.s.Said[i]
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
	m := &Message{From: spec.Owner, To: agent, Kind: Answer, Text: text, Cause: q.Cause}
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

// Said lists what the owner was told and asked.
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

// Trigger runs a schedule now. With a title, it does nothing while the work
// of an earlier run is open.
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
	m := &Message{From: schedule, To: x.Agent, Kind: Send, Text: x.Message, Trigger: name}
	if x.Title != "" {
		if slices.ContainsFunc(b.s.Messages, func(m *Message) bool { return m.Trigger == name && (m.Status == "open" || m.Status == "working") }) {
			return nil
		}
		m.Kind, m.Title = Delegate, x.Title
	}
	return b.add(m)
}

// Event tells the bridge that something happened outside. Only triggers that
// list the name react, and only if all their match values are in the payload.
func (b *Bridge) Event(capability, name string, payload map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.system.Capabilities[capability].Events[name]; !ok {
		return fmt.Errorf("the capability %q has no event %q", capability, name)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(b.system.Triggers)) {
		x := b.system.Triggers[k]
		if x.Event == nil || x.Paused || x.Event.Capability != capability || !slices.Contains(x.Event.Names, name) || !matches(payload, x.Event.Match) {
			continue
		}
		m := &Message{From: event, To: x.Agent, Kind: Send, Trigger: k, Text: strings.TrimSpace(fmt.Sprintf("%s\n\n%s: %s", x.Message, name, raw))}
		if x.Title != "" {
			m.Kind, m.Title = Delegate, x.Title
		}
		if err := b.add(m); err != nil {
			return err
		}
	}
	return nil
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
		if x.Paused || x.Schedule.Next(last).After(now) {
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
			b.s.Said = append(b.s.Said, &Said{Agent: agent, Question: true, Open: true, Period: period, Scope: scope,
				Text: fmt.Sprintf("The budget of %d tokens per %s is used up. Allow more until the next %s?", budget.Tokens, budget.Period, budget.Period)})
			_ = b.save()
		}
	}
	check(agent, b.system.Agents[agent].Budget)
	check("", b.system.Budget)
	return over
}

func (b *Bridge) period(scope string, budget *spec.Budget) string {
	layout := "2006-01-02"
	if budget.Period == "month" {
		layout = "2006-01"
	}
	return scope + "/" + b.now().UTC().Format(layout)
}

// next picks the oldest message that the agent can get now.
func (b *Bridge) next(agent string) *Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Stopped[agent] || b.spent(agent) {
		return nil
	}
	for _, m := range b.s.Messages {
		if m.To == agent && !m.Delivered && !m.Held && m.Status != "cancelled" {
			if m.Status == "open" {
				m.Status = "working"
				_ = b.save()
			}
			b.current[agent] = b.topic(m)
			return m
		}
	}
	return nil
}

// topic is the message that a turn is really about: an answer continues the
// message during which the agent asked.
func (b *Bridge) topic(m *Message) *Message {
	for m.Kind == Answer || m.Kind == Notice {
		cause := m.Cause
		if q := b.find(m.Replies); q != nil {
			cause = q.Cause
		}
		c := b.find(cause)
		if c == nil {
			return m
		}
		m = c
	}
	return m
}

func (b *Bridge) serve(ctx context.Context, agent string) {
	for {
		m := b.next(agent)
		if m == nil {
			select {
			case <-ctx.Done():
				return
			case <-b.wake[agent]:
			case <-time.After(30 * time.Second): // A new budget period may have begun.
			}
			continue
		}
		b.mu.Lock()
		text := b.render(m)
		b.mu.Unlock()
		turn, err := b.host.Turn(ctx, agent, m.ID, text)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, ErrFailed) {
			// The message stays. The host decides by its id whether it ran.
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
			continue
		}
		b.finish(agent, m, turn, err)
	}
}

// finish records a turn.
func (b *Bridge) finish(agent string, m *Message, turn Turn, failed error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	topic := b.current[agent]
	delete(b.current, agent)
	m.Delivered = true
	for scope, budget := range map[string]*spec.Budget{agent: b.system.Agents[agent].Budget, "": b.system.Budget} {
		if budget != nil {
			b.s.Tokens[b.period(scope, budget)] += turn.Tokens
		}
	}
	text := strings.TrimSpace(turn.Text)
	waits := slices.ContainsFunc(b.s.Messages, func(x *Message) bool {
		return x.From == agent && x.Cause == topic.ID && (x.Status == "open" || x.Status == "working")
	}) || slices.ContainsFunc(b.s.Said, func(s *Said) bool { return s.Agent == agent && s.Open && s.Cause == topic.ID })
	if failed != nil {
		text = "I could not finish: " + failed.Error()
	}
	open := topic.Status == "working" && !waits
	switch {
	case open && (failed != nil || topic.Reminded):
		if failed == nil {
			text = "The work ended without an answer."
		}
		topic.Status = "failed"
		if strings.HasPrefix(topic.From, "@") {
			b.s.Said = append(b.s.Said, &Said{Agent: agent, Text: text})
			break
		}
		_ = b.add(&Message{From: agent, To: topic.From, Kind: Answer, Text: text, Replies: topic.ID, Chain: topic.Chain})
	case topic.From == spec.Owner || (topic.From == schedule || topic.From == event) && topic.Kind == Send:
		if text != "" {
			b.s.Said = append(b.s.Said, &Said{Agent: agent, Text: text})
		}
	case open:
		topic.Reminded = true
		_ = b.add(&Message{From: system, To: agent, Kind: Notice, Cause: topic.ID, Chain: topic.Chain,
			Text: fmt.Sprintf("You ended your turn, but %s is still open. Use the tool `reply` with message_id %s.", topic.ID, topic.ID)})
	}
	_ = b.save()
}

// render is what the agent reads.
func (b *Bridge) render(m *Message) string {
	switch {
	case m.Kind == Answer && m.From == spec.Owner:
		return "The owner answers your question:\n\n" + m.Text
	case m.Kind == Answer:
		q, status := b.find(m.Replies), "answered"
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
