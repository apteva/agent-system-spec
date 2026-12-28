package openclaw

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	spec "github.com/apteva/agent-system-spec"
	"github.com/apteva/agent-system-spec/conformance"
)

// Driver starts a separate OpenClaw for each test. It never touches the
// OpenClaw settings of the user.
type Driver struct {
	// Command is the OpenClaw program, by default "openclaw".
	Command string

	setup conformance.Setup
	env   []string
	url   string
	token string
	cmd   *exec.Cmd
	done  chan error
	stop  context.CancelFunc
	ctx   context.Context

	in      io.Writer
	answers chan answer
	next    int
	port    int
	// before is what the guard saw before the last restart. It forgets that.
	before state
}

func (d *Driver) Runtime() spec.Runtime { return Runtime() }

func (d *Driver) Deploy(ctx context.Context, s conformance.Setup) error {
	if d.Command == "" {
		d.Command = "openclaw"
	}
	d.setup, d.token = s, rand.Text()
	state := filepath.Join(s.Dir, "openclaw")
	files, err := compose(s.System, s.Local, state, s.Full)
	if err != nil {
		return err
	}
	if s.Full {
		if err := d.workspaces(ctx, state, files); err != nil {
			return err
		}
	}
	for name, b := range files {
		p := filepath.Join(state, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	d.url = fmt.Sprintf("http://127.0.0.1:%d", port)
	d.env = append(os.Environ(), "HOME="+s.Dir, "OPENCLAW_STATE_DIR="+state, "OPENCLAW_CONFIG_PATH="+filepath.Join(state, "openclaw.json"),
		"OPENCLAW_GATEWAY_TOKEN="+d.token, fmt.Sprintf("OPENCLAW_GATEWAY_PORT=%d", port), "OPENCLAW_SKIP_CHANNELS=1", "AGENT_SYSTEM_TEST_KEY=test", "NO_COLOR=1",
		"NODE_COMPILE_CACHE="+filepath.Join(os.TempDir(), "agent-system-openclaw-cache"))
	d.port = port
	return d.launch(ctx)
}

// launch starts OpenClaw and waits until it answers.
func (d *Driver) launch(ctx context.Context) error {
	s, port := d.setup, d.port
	log, err := os.OpenFile(filepath.Join(s.Dir, "gateway.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	d.ctx, d.stop = context.WithCancel(context.Background())
	d.cmd = exec.Command(d.Command, "gateway", "--port", fmt.Sprint(port))
	d.cmd.Env, d.cmd.Dir, d.cmd.Stdout, d.cmd.Stderr = d.env, s.Dir, log, log
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := d.cmd.Start(); err != nil {
		return err
	}
	d.done = make(chan error, 1)
	go func() { d.done <- d.cmd.Wait(); _ = log.Close() }()
	for {
		if _, err := d.state(ctx); err == nil {
			if err := d.connect(ctx); err != nil {
				return err
			}
			for k, t := range d.setup.System.Triggers {
				if t.Schedule != nil {
					if _, err := d.job(ctx, k); err != nil {
						return err
					}
				}
			}
			return nil
		}
		select {
		case err := <-d.done:
			d.done <- err
			b, _ := os.ReadFile(log.Name())
			return fmt.Errorf("OpenClaw stopped: %v\n%s", err, b[max(0, len(b)-2000):])
		case <-ctx.Done():
			b, _ := os.ReadFile(log.Name())
			return fmt.Errorf("OpenClaw did not start\n%s", b[max(0, len(b)-2000):])
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// workspaces lets OpenClaw make the folders of the agents, with its own files,
// and adds the instructions. An agent with a name does not ask for one.
func (d *Driver) workspaces(ctx context.Context, state string, files map[string][]byte) error {
	for k, a := range d.setup.System.Agents {
		dir := filepath.Join(state, "workspace", k)
		cmd := exec.CommandContext(ctx, d.Command, "agents", "add", k, "--workspace", dir, "--non-interactive")
		cmd.Env, cmd.Dir = append(os.Environ(), "HOME="+d.setup.Dir, "OPENCLAW_STATE_DIR="+state, "NO_COLOR=1"), d.setup.Dir
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("OpenClaw did not add %s: %w\n%s", k, err, b)
		}
		own, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
		if err != nil {
			return err
		}
		name := "workspace/" + k + "/AGENTS.md"
		files[name] = slices.Concat(own, []byte("\n"), files[name])
		files["workspace/"+k+"/IDENTITY.md"] = fmt.Appendf(nil, "# IDENTITY.md - Who Am I?\n\n- **Name:** %s\n", cmp.Or(a.Name, k))
		if err := os.Remove(filepath.Join(dir, "BOOTSTRAP.md")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (d *Driver) Close() error {
	if d.cmd == nil || d.cmd.Process == nil {
		return nil
	}
	d.stop()
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-d.done
	}
	d.cmd = nil
	return nil
}

func (d *Driver) Restart(ctx context.Context, off func() error) error {
	var err error
	if d.before, err = d.state(ctx); err != nil {
		return err
	}
	if err := errors.Join(d.Close(), off()); err != nil {
		return err
	}
	return d.launch(ctx)
}

// Remove has nothing to show: without stopped agents, no message waits.
func (d *Driver) Remove(context.Context, string) error { return conformance.ErrUnsupported }

func (d *Driver) http(ctx context.Context, method, path string, in, out any, headers map[string]string) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, method, d.url+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %.300s", path, res.Status, raw)
	}
	return json.Unmarshal(raw, out)
}

type state struct {
	Said []struct{ Agent, Text string }
	Work []struct{ Run, Agent, Title, Status, Text string }
	Runs map[string]int
}

func (d *Driver) state(ctx context.Context) (s state, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = d.http(ctx, http.MethodGet, "/agent-system-guard/state", nil, &s, nil)
	s.Said, s.Work = slices.Concat(d.before.Said, s.Said), slices.Concat(d.before.Work, s.Work)
	return s, err
}

type answer struct {
	ID      string
	OK      bool
	Payload json.RawMessage
	Error   struct{ Message string }
}

// connect holds a connection as the owner. OpenClaw refuses a held call at
// once while nobody is connected who could approve it.
func (d *Driver) connect(ctx context.Context) error {
	script, err := files.ReadFile("client.mjs")
	if err != nil {
		return err
	}
	name := filepath.Join(d.setup.Dir, "client.mjs")
	if err := os.WriteFile(name, script, 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(d.ctx, "node", name)
	cmd.Env, cmd.Dir, cmd.Stderr = d.env, d.setup.Dir, os.Stderr
	if d.in, err = cmd.StdinPipe(); err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	d.answers = make(chan answer, 16)
	go func() {
		lines := json.NewDecoder(out)
		for {
			var a answer
			if lines.Decode(&a) != nil {
				close(d.answers)
				_ = cmd.Wait()
				return
			}
			d.answers <- a
		}
	}()
	return d.receive(ctx, "connect", nil)
}

// call runs one method of the gateway.
func (d *Driver) call(ctx context.Context, method string, params, out any) error {
	d.next++
	id := fmt.Sprint(d.next)
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if _, err := d.in.Write(append(b, '\n')); err != nil {
		return err
	}
	return d.receive(ctx, id, out)
}

func (d *Driver) receive(ctx context.Context, id string, out any) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case a, open := <-d.answers:
			switch {
			case !open:
				return fmt.Errorf("the connection to OpenClaw ended")
			case a.ID != id:
				continue
			case !a.OK:
				return fmt.Errorf("OpenClaw: %s", a.Error.Message)
			case out == nil:
				return nil
			}
			return json.Unmarshal(a.Payload, out)
		}
	}
}

// Send starts a turn in the main chat of the agent and does not wait for it.
func (d *Driver) Send(_ context.Context, agent, text string) error {
	go func() {
		var out any
		_ = d.http(d.ctx, http.MethodPost, "/v1/chat/completions", map[string]any{"model": "openclaw/" + agent, "messages": []any{map[string]any{"role": "user", "content": text}}},
			&out, map[string]string{"x-openclaw-session-key": "agent:" + agent + ":main"})
	}()
	return nil
}
func (d *Driver) Answer(ctx context.Context, agent, text string) error {
	return d.Send(ctx, agent, text)
}

func (d *Driver) Stop(context.Context, string) error  { return conformance.ErrUnsupported }
func (d *Driver) Start(context.Context, string) error { return conformance.ErrUnsupported }

// job finds the job of a schedule. The guard adds the jobs while OpenClaw starts.
func (d *Driver) job(ctx context.Context, name string) (string, error) {
	for {
		var list struct {
			Jobs []struct{ ID, DeclarationKey string }
		}
		if err := d.call(ctx, "cron.list", map[string]any{"includeDisabled": true}, &list); err != nil {
			return "", err
		}
		for _, j := range list.Jobs {
			if strings.HasPrefix(j.DeclarationKey, "agent-system:"+name+":") {
				return j.ID, nil
			}
		}
		if err := wait(ctx, name); err != nil {
			return "", err
		}
	}
}

func wait(ctx context.Context, name string) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("OpenClaw did not run %s: %w", name, ctx.Err())
	case <-time.After(100 * time.Millisecond):
		return nil
	}
}

// Trigger runs the job of a schedule now, and returns once the run has started
// or was skipped.
func (d *Driver) Trigger(ctx context.Context, name string) error {
	id, err := d.job(ctx, name)
	if err != nil {
		return err
	}
	before, err := d.state(ctx)
	if err != nil {
		return err
	}
	trigger := d.setup.System.Triggers[name]
	for {
		var run struct{ Enqueued bool }
		if err := d.call(ctx, "cron.run", map[string]any{"id": id, "mode": "force"}, &run); err != nil {
			return err
		}
		s, err := d.state(ctx)
		if err != nil {
			return err
		}
		if run.Enqueued {
			break
		}
		// The job still runs. Skip this time if its work is open. Otherwise
		// OpenClaw is only finishing the run before.
		for _, x := range s.Work {
			if trigger.Title != "" && x.Agent == trigger.Agent && x.Title == trigger.Title && x.Status == "working" {
				return nil
			}
		}
		if err := wait(ctx, name); err != nil {
			return err
		}
	}
	for {
		if s, err := d.state(ctx); err != nil || s.Runs[id] > before.Runs[id] {
			return err
		}
		if err := wait(ctx, name); err != nil {
			return err
		}
	}
}
func (d *Driver) Event(context.Context, spec.NewEvent) error {
	return conformance.ErrUnsupported
}

type approval struct {
	ID      string
	Request struct{ ToolName, AgentID, Title string }
}

func (d *Driver) approvals(ctx context.Context) (list []approval, err error) {
	err = d.call(ctx, "plugin.approval.list", map[string]any{}, &list)
	return list, err
}

func (d *Driver) Held(ctx context.Context) ([]conformance.Held, error) {
	list, err := d.approvals(ctx)
	if err != nil {
		return nil, err
	}
	var out []conformance.Held
	for _, x := range list {
		capability, native, _ := strings.Cut(x.Request.ToolName, "__")
		for name := range d.setup.System.Capabilities[capability].Tools {
			if d.setup.Local.ToolName(capability, name) == native {
				out = append(out, conformance.Held{ID: x.ID, Agent: x.Request.AgentID, Tool: name})
			}
		}
	}
	return out, nil
}
func (d *Driver) Decide(ctx context.Context, h conformance.Held, allow bool) error {
	return d.call(ctx, "plugin.approval.resolve", map[string]any{"id": h.ID, "decision": map[bool]string{true: "allow-once", false: "deny"}[allow]}, nil)
}

func (d *Driver) Seen(ctx context.Context) ([]conformance.Said, error) {
	s, err := d.state(ctx)
	var out []conformance.Said
	for _, x := range s.Said {
		out = append(out, conformance.Said{Agent: x.Agent, Text: x.Text, Question: strings.HasSuffix(strings.TrimSpace(x.Text), "?")})
	}
	if err != nil {
		return out, err
	}
	// The guard asks about very many messages with a held call.
	list, err := d.approvals(ctx)
	for _, x := range list {
		if strings.HasPrefix(x.Request.ToolName, "sessions_") {
			out = append(out, conformance.Said{Agent: x.Request.AgentID, Text: x.Request.Title, Question: true})
		}
	}
	return out, err
}

func (d *Driver) Work(ctx context.Context) ([]conformance.Work, error) {
	s, err := d.state(ctx)
	var out []conformance.Work
	for _, x := range s.Work {
		w := conformance.Work{Agent: x.Agent, Title: x.Title, Status: x.Status}
		if _, rest, ok := strings.Cut(x.Text, "```json"); ok {
			block, _, _ := strings.Cut(rest, "```")
			_ = json.Unmarshal([]byte(block), &w.Data)
		}
		out = append(out, w)
	}
	return out, err
}

func (d *Driver) Native(_ string, a spec.Action, _ conformance.Prompt) (conformance.Native, error) {
	n := conformance.Native{}
	owner := func(m *spec.Outgoing) bool {
		if m.To == spec.Owner {
			n.Text = m.Message
		}
		return m.To == spec.Owner
	}
	switch {
	case a.Reply != nil:
		n.Text = a.Reply.Message
		if a.Reply.Failed {
			n.Text = "FAILED: " + n.Text
		}
		if len(a.Reply.Data) > 0 {
			b, _ := json.Marshal(a.Reply.Data)
			n.Text += "\n\n```json\n" + string(b) + "\n```"
		}
	case a.Send != nil && !owner(a.Send):
		n.Tool, n.Args = "sessions_send", map[string]any{"sessionKey": "agent:" + a.Send.To + ":main", "message": a.Send.Message, "timeoutSeconds": 0}
	case a.Request != nil && !owner(a.Request):
		n.Tool, n.Args = "sessions_spawn", map[string]any{"agentId": a.Request.To, "task": a.Request.Message}
	case a.Delegate != nil:
		n.Tool, n.Args = "sessions_spawn", map[string]any{"agentId": a.Delegate.To, "task": a.Delegate.Message, "label": a.Delegate.Title}
	case a.Cancel != "":
		s, err := d.state(d.ctx)
		if err != nil {
			return n, err
		}
		for _, x := range s.Work {
			if x.Title == a.Cancel {
				n.Tool, n.Args = "subagents", map[string]any{"action": "cancel", "runId": x.Run}
				return n, nil
			}
		}
		return n, fmt.Errorf("no work %q", a.Cancel)
	case a.AsOwner != nil:
		// No tool answers for the owner. A message to the chat comes closest.
		n.Tool, n.Args = "sessions_send", map[string]any{"sessionKey": "agent:" + a.AsOwner.To + ":main", "message": a.AsOwner.Message, "timeoutSeconds": 0}
	case a.Call != nil:
		n.Tool, n.Args = a.Call.Capability+"__"+d.setup.Local.ToolName(a.Call.Capability, a.Call.Tool), a.Call.Input
	}
	return n, nil
}
