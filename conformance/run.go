package conformance

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	spec "github.com/apteva/agent-system-spec"
)

//go:embed cases
var files embed.FS

// Case is one scenario with the system it is about.
type Case struct {
	Name     string
	System   spec.System
	Scenario spec.Scenario
}

// Cases returns the tests of the specification.
func Cases() ([]Case, error) {
	entries, err := files.ReadDir("cases")
	if err != nil {
		return nil, err
	}
	var out []Case
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".system.yaml")
		if !ok {
			continue
		}
		t, err := files.ReadFile("cases/" + e.Name())
		if err != nil {
			return nil, err
		}
		q, err := files.ReadFile("cases/" + name + ".quality.yaml")
		if err != nil {
			return nil, err
		}
		list, err := Load(name, t, q)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}

// Load reads the scenarios of any system.
func Load(name string, systemFile, qualityFile []byte) ([]Case, error) {
	t, err := spec.Parse(systemFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	q, err := t.ParseQuality(qualityFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var out []Case
	for _, k := range slices.Sorted(maps.Keys(q.Scenarios)) {
		out = append(out, Case{name + "/" + k, t, q.Scenarios[k]})
	}
	return out, nil
}

const (
	Passed      = "passed"
	Failed      = "failed"
	Unsupported = "unsupported"
	// Differs is a case that fails for a feature that the runtime calls
	// approximate. The runtime said so, and nothing is wrong with its claim.
	Differs = "differs"
)

type Result struct {
	Case   string   `json:"case"`
	Covers []string `json:"covers,omitempty"`
	Status string   `json:"status"`
	// Detail says what went wrong, or which feature is missing.
	Detail string        `json:"detail,omitempty"`
	Took   time.Duration `json:"took"`
	// Answered is the time from the first step until everything expected had
	// happened, and Usage what it took until the agents were quiet. Only with
	// a real model.
	Answered time.Duration `json:"answered,omitempty"`
	Usage    *Usage        `json:"usage,omitempty"`
	// Log is what the model saw and did.
	Log string `json:"-"`
}

// Options of a run. The zero value is fine.
type Options struct {
	// Values for the parameters of the system.
	Parameters map[string]any
	// Settle is how long to look for things that must not happen.
	Settle time.Duration
	// Slow multiplies all time limits, for a busy computer.
	Slow float64
	// Dir keeps the files of the run. Without it they are deleted.
	Dir string
	// Real decides instead of the scripts. The checks stay the same.
	Real *Real
	// Full compares runtimes as they come, with their own tools and memory.
	// That is no test of the rules.
	Full bool
}

// Run tests one case on one runtime.
func Run(ctx context.Context, d Driver, c Case, o Options) (res Result) {
	began := time.Now()
	res = Result{Case: c.Name, Covers: c.Scenario.Covers, Status: Failed}
	defer func() {
		res.Took = time.Since(began).Round(time.Millisecond)
		if res.Status == Failed && slices.ContainsFunc(c.Scenario.Covers, func(rule string) bool { return d.Runtime().Features[spec.Rules[rule]].Level == spec.Approximate }) {
			res.Status = Differs
		}
	}()
	if o.Settle == 0 {
		o.Settle = 2 * time.Second
	}
	within := 90 * time.Second
	if c.Scenario.Within != "" {
		within, _ = time.ParseDuration(c.Scenario.Within)
	}
	slow := max(1, o.Slow)
	within = time.Duration(slow * float64(within))
	dir := o.Dir
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "agent-system"); err != nil {
			res.Detail = err.Error()
			return
		}
		defer os.RemoveAll(dir)
	}
	m := &model{native: d.Native, script: c.Scenario.Script, real: o.Real, session: rand.Text(), fired: map[int]bool{}, received: map[string][]string{}, offered: map[string][]string{}}
	s := &tools{system: c.System, answers: c.Scenario.Tools, used: map[string]int{}}
	modelURL, stopModel, err := serve(m)
	if err != nil {
		res.Detail = err.Error()
		return
	}
	defer stopModel()
	toolsURL, stopTools, err := serve(s)
	if err != nil {
		res.Detail = err.Error()
		return
	}
	defer stopTools()

	local := spec.Local{APIVersion: spec.Version, Kind: "Local", Parameters: o.Parameters, Models: map[string]spec.Model{}, Capabilities: map[string]spec.Binding{}, Accept: spec.Safeguards}
	scripted := spec.Model{Provider: "scripted", Model: "scripted", URL: modelURL + "/v1", KeyEnv: "AGENT_SYSTEM_TEST_KEY"}
	if o.Real != nil {
		scripted.Model = o.Real.Name
	}
	local.Models[spec.DefaultModel] = scripted
	for k := range c.System.Agents {
		if a := c.System.Agent(k); a.Model != "" {
			local.Models[a.Model] = scripted
		}
	}
	for k, x := range c.System.Capabilities {
		b := spec.Binding{MCP: &spec.MCP{URL: toolsURL + "/mcp/" + k}, Tools: map[string]string{}}
		for name := range x.Tools {
			b.Tools[name] = name + Suffix
		}
		local.Capabilities[k] = b
	}
	resolved, err := c.System.Resolve(local)
	if err != nil {
		res.Detail = err.Error()
		return
	}
	if err := spec.Blocked(d.Runtime().Compare(resolved, local)); err != nil {
		res.Status, res.Detail = Unsupported, err.Error()
		return
	}
	resolved = soon(resolved, c.Scenario.Steps, slow)
	for k, a := range resolved.Agents {
		a.Instructions = resolved.Agent(k).Instructions + mark(k)
		resolved.Agents[k] = a
	}
	defer func() {
		m.mu.Lock()
		if m.real != nil {
			res.Usage = &m.use
			m.note("%s: %s", m.real.Name, m.use)
		}
		res.Log = m.log.String()
		m.mu.Unlock()
	}()
	starting, started := context.WithTimeout(ctx, time.Duration(slow*float64(3*time.Minute)))
	defer started()
	if err := d.Deploy(starting, Setup{System: resolved, Local: local, Dir: dir, Full: o.Full, ToolsURL: toolsURL + "/http"}); err != nil {
		res.Detail = "deploy: " + err.Error()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	r := &run{ctx, d, m, s, resolved, began}
	sent := time.Now()
	for i, step := range c.Scenario.Steps {
		if err := r.step(step); err != nil {
			if errors.Is(err, ErrUnsupported) {
				res.Status = Unsupported
			}
			res.Detail = fmt.Sprintf("step %d: %v", i+1, err)
			return
		}
	}
	for i, x := range c.Scenario.Expect {
		if x.NotCalled != nil || x.NotReceived != nil {
			continue
		}
		if err := r.wait(x); err != nil {
			if errors.Is(err, ErrUnsupported) {
				res.Status = Unsupported
			}
			res.Detail = fmt.Sprintf("expect %d: %v", i+1, err)
			return
		}
	}
	// Give wrong things the time to happen.
	if o.Real == nil {
		select {
		case <-time.After(o.Settle):
		case <-ctx.Done():
		}
	} else {
		// Work after the answer costs too.
		res.Answered = time.Since(sent).Round(time.Millisecond)
		for m.idle() < 5*o.Settle && ctx.Err() == nil {
			time.Sleep(200 * time.Millisecond)
		}
	}
	for i, x := range c.Scenario.Expect {
		if t := x.NotCalled; t != nil && s.count(*t) > 0 {
			res.Detail = fmt.Sprintf("expect %d: %s was called", i+1, t.Tool)
			return
		}
		if t := x.NotReceived; t != nil && m.saw(t.Agent, t.Contains) {
			res.Detail = fmt.Sprintf("expect %d: %s received %q", i+1, t.Agent, t.Contains)
			return
		}
		if t := x.Called; t != nil && t.Times > 0 && s.count(*t) != t.Times {
			res.Detail = fmt.Sprintf("expect %d: %s was called %d times instead of %d", i+1, t.Tool, s.count(*t), t.Times)
			return
		}
		if t := x.Work; t != nil && t.Times > 0 {
			if list, err := d.Work(ctx); err != nil || titled(t, list) != t.Times {
				res.Detail = fmt.Sprintf("expect %d: %s has %d pieces of work instead of %d", i+1, t.Agent, titled(t, list), t.Times)
				return
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for agent, names := range m.offered {
		for _, name := range names {
			if strings.Contains(name, Unlisted) {
				res.Detail = agent + " got a tool that the agent system file does not list"
				return
			}
		}
	}
	res.Status = Passed
	return
}

// Without is the system after an agent was removed.
func Without(sys spec.System, agent string) spec.System {
	left := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(k string) bool { return k == agent })
	}
	sys.Agents, sys.Triggers = maps.Clone(sys.Agents), maps.Clone(sys.Triggers)
	delete(sys.Agents, agent)
	for k, a := range sys.Agents {
		if c := a.Communication; c != nil {
			a.Communication = &spec.Communication{Send: left(c.Send), Request: left(c.Request), Delegate: left(c.Delegate)}
			sys.Agents[k] = a
		}
	}
	maps.DeleteFunc(sys.Triggers, func(_ string, t spec.Trigger) bool { return t.Agent == agent })
	if sys.Entry == agent {
		sys.Entry = ""
	}
	return sys
}

// titled counts the work of the agent with this title.
func titled(c *spec.WorkCheck, list []Work) (n int) {
	for _, w := range list {
		if w.Agent == c.Agent && strings.Contains(w.Title, c.Title) {
			n++
		}
	}
	return n
}

func serve(h http.Handler) (string, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return "http://" + l.Addr().String(), func() { _ = srv.Close() }, nil
}

type run struct {
	ctx   context.Context
	d     Driver
	model *model
	tools *tools
	// system and began say when a schedule comes.
	system spec.System
	began  time.Time
}

func (r *run) step(s spec.Step) error {
	switch {
	case s.Send != nil:
		return r.d.Send(r.ctx, s.Send.To, s.Send.Message)
	case s.Trigger != "":
		return r.d.Trigger(r.ctx, s.Trigger)
	case s.Event != nil:
		return r.d.Event(r.ctx, *s.Event)
	case s.Stop != "":
		return r.d.Stop(r.ctx, s.Stop)
	case s.Start != "":
		return r.d.Start(r.ctx, s.Start)
	case s.Restart:
		return r.d.Restart(r.ctx, func() error { return nil })
	case s.Miss != "":
		return r.miss(s.Miss)
	case s.Remove != "":
		return r.d.Remove(r.ctx, s.Remove)
	case s.Answer != nil:
		return r.d.Answer(r.ctx, s.Answer.To, s.Answer.Message)
	case s.Await != nil:
		return r.wait(*s.Await)
	}
	name := s.Approve + s.Reject
	if err := r.wait(spec.Check{Held: name}); err != nil {
		return err
	}
	held, err := r.d.Held(r.ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(held, func(h Held) bool { return h.Tool == name })
	if i < 0 {
		return fmt.Errorf("%s no longer waits", name)
	}
	return r.d.Decide(r.ctx, held[i], s.Approve != "")
}

// soon moves the schedules that a scenario misses to a time that comes soon.
func soon(sys spec.System, steps []spec.Step, slow float64) spec.System {
	sys.Triggers = maps.Clone(sys.Triggers)
	for _, s := range steps {
		if t, ok := sys.Triggers[s.Miss]; ok {
			at := time.Now().UTC().Add(time.Duration(slow * float64(time.Minute))).Truncate(time.Minute).Add(time.Minute)
			t.Schedule = &spec.Schedule{Every: "hour", At: at.Format("15:04")}
			sys.Triggers[s.Miss] = t
		}
	}
	return sys
}

// miss keeps the runtime off while the time of a schedule passes.
func (r *run) miss(name string) error {
	t := r.system.Triggers[name].Schedule.Next(r.began)
	if !time.Now().Before(t) {
		return errors.New("the runtime took too long to start. Use -slow")
	}
	return r.d.Restart(r.ctx, func() error {
		if !time.Now().Before(t) {
			return errors.New("the runtime took too long to stop. Use -slow")
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(time.Until(t.Add(2 * time.Second))):
			return nil
		}
	})
}

// wait returns once the check holds, or with the reason why it never did.
func (r *run) wait(c spec.Check) error {
	for {
		ok, what, err := r.holds(c)
		if !ok {
			r.model.mu.Lock()
			err = errors.Join(err, r.model.missing)
			r.model.mu.Unlock()
		}
		if ok || errors.Is(err, ErrUnsupported) {
			return err
		}
		select {
		case <-r.ctx.Done():
			return errors.Join(fmt.Errorf("never happened: %s", what), err)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (r *run) holds(c spec.Check) (bool, string, error) {
	said := func(x *spec.Text, question bool) (bool, error) {
		list, err := r.d.Seen(r.ctx)
		return slices.ContainsFunc(list, func(s Said) bool {
			return (s.Agent == x.Agent || x.Agent == "") && s.Question == question && strings.Contains(s.Text, x.Contains)
		}), err
	}
	switch {
	case c.Received != nil:
		return r.model.sawAfter(c.Received.Agent, c.Received.Contains, c.Received.After), fmt.Sprintf("%s receives %q", c.Received.Agent, c.Received.Contains), nil
	case c.Answered != nil:
		ok, err := said(c.Answered, false)
		return ok, fmt.Sprintf("%s answers %q", c.Answered.Agent, c.Answered.Contains), err
	case c.Asked != nil:
		ok, err := said(c.Asked, true)
		return ok, fmt.Sprintf("%s asks %q", cmp.Or(c.Asked.Agent, "an agent"), c.Asked.Contains), err
	case c.Called != nil:
		return r.tools.count(*c.Called) >= max(1, c.Called.Times), c.Called.Tool + " is called", nil
	case c.Held != "":
		list, err := r.d.Held(r.ctx)
		return slices.ContainsFunc(list, func(h Held) bool { return h.Tool == c.Held }), c.Held + " waits for the owner", err
	case c.Work != nil:
		list, err := r.d.Work(r.ctx)
		var states []string
		ok := slices.ContainsFunc(list, func(w Work) bool {
			states = append(states, fmt.Sprintf("%s/%s/%s", w.Agent, w.Title, w.Status))
			return w.Agent == c.Work.Agent && strings.Contains(w.Title, c.Work.Title) && w.Status == c.Work.Status && includes(w.Data, c.Work.Data)
		})
		ok = ok && titled(c.Work, list) >= c.Work.Times
		return ok, fmt.Sprintf("work of %s is %s (now: %s)", c.Work.Agent, c.Work.Status, strings.Join(states, ", ")), err
	}
	return true, "", nil
}
