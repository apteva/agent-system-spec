package conformance

import (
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

	team "github.com/apteva/agent-system-spec"
)

//go:embed cases
var files embed.FS

// Case is one scenario with the team it is about.
type Case struct {
	Name     string
	Team     team.Team
	Scenario team.Scenario
}

// Cases returns the tests of the specification.
func Cases() ([]Case, error) {
	entries, err := files.ReadDir("cases")
	if err != nil {
		return nil, err
	}
	var out []Case
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".team.yaml")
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

// Load reads the scenarios of any team.
func Load(name string, teamFile, qualityFile []byte) ([]Case, error) {
	t, err := team.Parse(teamFile)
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
	// Log is what the model saw and did.
	Log string `json:"-"`
}

// Options of a run. The zero value is fine.
type Options struct {
	// Values for the parameters of the team.
	Parameters map[string]any
	// Settle is how long to look for things that must not happen.
	Settle time.Duration
	// Slow multiplies all time limits, for a busy computer.
	Slow float64
	// Dir keeps the files of the run. Without it they are deleted.
	Dir string
	// Real decides instead of the scripts. The checks stay the same.
	Real *Real
}

// Run tests one case on one runtime.
func Run(ctx context.Context, d Driver, c Case, o Options) (res Result) {
	began := time.Now()
	res = Result{Case: c.Name, Covers: c.Scenario.Covers, Status: Failed}
	defer func() {
		res.Took = time.Since(began).Round(time.Millisecond)
		if res.Status == Failed && slices.ContainsFunc(c.Scenario.Covers, func(rule string) bool { return d.Runtime().Features[team.Rules[rule]].Level == team.Approximate }) {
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
		if dir, err = os.MkdirTemp("", "team"); err != nil {
			res.Detail = err.Error()
			return
		}
		defer os.RemoveAll(dir)
	}
	m := &model{native: d.Native, script: c.Scenario.Script, real: o.Real, session: rand.Text(), fired: map[int]bool{}, received: map[string][]string{}, offered: map[string][]string{}}
	s := &tools{team: c.Team, answers: c.Scenario.Tools, used: map[string]int{}}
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

	local := team.Local{APIVersion: team.Version, Kind: "Local", Parameters: o.Parameters, Models: map[string]team.Model{}, Capabilities: map[string]team.Binding{}, Accept: team.Safeguards}
	scripted := team.Model{Provider: "scripted", Model: "scripted", URL: modelURL + "/v1", KeyEnv: "TEAM_TEST_KEY"}
	local.Models[team.DefaultModel] = scripted
	for k := range c.Team.Agents {
		if a := c.Team.Agent(k); a.Model != "" {
			local.Models[a.Model] = scripted
		}
	}
	for k, x := range c.Team.Capabilities {
		b := team.Binding{MCP: &team.MCP{URL: toolsURL + "/mcp/" + k}, Tools: map[string]string{}}
		for name := range x.Tools {
			b.Tools[name] = name + Suffix
		}
		local.Capabilities[k] = b
	}
	resolved, err := c.Team.Resolve(local)
	if err != nil {
		res.Detail = err.Error()
		return
	}
	if err := team.Blocked(d.Runtime().Compare(resolved, local)); err != nil {
		res.Status, res.Detail = Unsupported, err.Error()
		return
	}
	for k, a := range resolved.Agents {
		a.Instructions = resolved.Agent(k).Instructions + mark(k)
		resolved.Agents[k] = a
	}
	defer func() {
		m.mu.Lock()
		if m.real != nil {
			m.note("%d calls and %d tokens of %s", m.calls, m.tokens, m.real.Name)
		}
		res.Log = m.log.String()
		m.mu.Unlock()
	}()
	starting, started := context.WithTimeout(ctx, time.Duration(slow*float64(3*time.Minute)))
	defer started()
	if err := d.Deploy(starting, Setup{Team: resolved, Local: local, Dir: dir, ToolsURL: toolsURL + "/http"}); err != nil {
		res.Detail = "deploy: " + err.Error()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	r := &run{ctx, d, m, s}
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
			res.Detail = fmt.Sprintf("expect %d: %v", i+1, err)
			return
		}
	}
	// Give wrong things the time to happen.
	select {
	case <-time.After(o.Settle):
	case <-ctx.Done():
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
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for agent, names := range m.offered {
		for _, name := range names {
			if strings.Contains(name, Unlisted) {
				res.Detail = agent + " got a tool that the team file does not list"
				return
			}
		}
	}
	res.Status = Passed
	return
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
}

func (r *run) step(s team.Step) error {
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
	case s.Answer != nil:
		return r.d.Answer(r.ctx, s.Answer.To, s.Answer.Message)
	case s.Await != nil:
		return r.wait(*s.Await)
	}
	name := s.Approve + s.Reject
	if err := r.wait(team.Check{Held: name}); err != nil {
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

// wait returns once the check holds, or with the reason why it never did.
func (r *run) wait(c team.Check) error {
	for {
		ok, what, err := r.holds(c)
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

func (r *run) holds(c team.Check) (bool, string, error) {
	said := func(x *team.Text, question bool) (bool, error) {
		list, err := r.d.Seen(r.ctx)
		return slices.ContainsFunc(list, func(s Said) bool {
			return s.Agent == x.Agent && s.Question == question && strings.Contains(s.Text, x.Contains)
		}), err
	}
	switch {
	case c.Received != nil:
		return r.model.saw(c.Received.Agent, c.Received.Contains), fmt.Sprintf("%s receives %q", c.Received.Agent, c.Received.Contains), nil
	case c.Answered != nil:
		ok, err := said(c.Answered, false)
		return ok, fmt.Sprintf("%s answers %q", c.Answered.Agent, c.Answered.Contains), err
	case c.Asked != nil:
		ok, err := said(c.Asked, true)
		return ok, fmt.Sprintf("%s asks %q", c.Asked.Agent, c.Asked.Contains), err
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
		return ok, fmt.Sprintf("work of %s is %s (now: %s)", c.Work.Agent, c.Work.Status, strings.Join(states, ", ")), err
	}
	return true, "", nil
}
