package apteva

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
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	spec "github.com/apteva/agent-system-spec"
	"github.com/apteva/agent-system-spec/conformance"
)

// Driver starts a separate Apteva server for each test, with its own empty
// home, and a test account that exists only there.
type Driver struct {
	// Command is the program apteva-server, with apteva-core next to it.
	Command string

	setup  conformance.Setup
	base   string
	token  string
	client *http.Client
	system string
	agents map[string]int64
	// stopped agents stay off after a restart.
	stopped                map[string]bool
	command, port, project string
	cmd                    *exec.Cmd
	done                   chan struct{}

	// asked holds the call of each agent that may wait for a decision.
	mu    sync.Mutex
	asked map[string]conformance.Native
}

func (d *Driver) Runtime() spec.Runtime { return Runtime() }

func (d *Driver) Deploy(ctx context.Context, s conformance.Setup) error {
	if d.Command == "" {
		d.Command = "apteva-server"
	}
	command, err := exec.LookPath(d.Command)
	if err != nil {
		return err
	}
	files, err := compose(s.System, s.Local, s.Full)
	if err != nil {
		return err
	}
	files["integrations/"+local+".json"], _ = json.Marshal(obj{"slug": local, "name": "Models", "base_url": "{{base_url}}",
		"auth":    obj{"types": []string{"api_key"}, "headers": obj{"Authorization": "Bearer {{api_key}}"}, "credential_fields": []obj{{"name": "api_key", "label": "Key"}, {"name": "base_url", "label": "Address"}}},
		"tools":   []obj{{"name": "list_models", "description": "List models", "method": "GET", "path": "/models", "input_schema": obj{"type": "object", "properties": obj{}}}},
		"runtime": obj{"role": "llm", "provider_key": local, "env": obj{"APTEVA_MODELS_API_KEY": "{{credentials.api_key}}"}}})
	for name, b := range files {
		p := filepath.Join(s.Dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := fmt.Sprint(free.Addr().(*net.TCPAddr).Port)
	_ = free.Close()
	if err := os.MkdirAll(filepath.Join(s.Dir, "home"), 0o700); err != nil {
		return err
	}
	d.setup, d.token, d.asked, d.stopped = s, rand.Text(), map[string]conformance.Native{}, map[string]bool{}
	d.base = "http://127.0.0.1:" + port + "/api"
	jar, _ := cookiejar.New(nil)
	d.client = &http.Client{Jar: jar, Timeout: 60 * time.Second}
	d.command, d.port = command, port
	if err := d.launch(ctx); err != nil {
		return err
	}
	return d.deploy(ctx, files["system.json"])
}

// launch starts the server and waits until it answers.
func (d *Driver) launch(ctx context.Context) error {
	s, command, port, home := d.setup, d.command, d.port, filepath.Join(d.setup.Dir, "home")
	log, err := os.OpenFile(filepath.Join(s.Dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	d.cmd = exec.Command(command)
	// Nothing outside this machine is needed.
	d.cmd.Env = []string{"HOME=" + home, "APTEVA_HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "PORT=" + port,
		"CORE_CMD=" + filepath.Join(filepath.Dir(command), "apteva-core"), "APTEVA_SETUP_TOKEN=" + d.token, "APPS_DIR=" + filepath.Join(s.Dir, "integrations"),
		"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost", "APTEVA_ALLOW_PRIVATE_INTEGRATION_HOSTS=1"}
	d.cmd.Dir, d.cmd.Stdout, d.cmd.Stderr = home, log, log
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := d.cmd.Start(); err != nil {
		d.cmd = nil
		return err
	}
	d.done = make(chan struct{})
	go func() { _ = d.cmd.Wait(); _ = log.Close(); close(d.done) }()
	return d.until(ctx, func() error { return d.call(ctx, http.MethodGet, "/health", nil, nil) })
}

// Restart also stops the agents. Apteva starts those that ran before.
func (d *Driver) Restart(ctx context.Context, off func() error) error {
	if err := errors.Join(d.Close(), off()); err != nil {
		return err
	}
	if err := d.launch(ctx); err != nil {
		return err
	}
	return d.running(ctx)
}

func (d *Driver) Remove(ctx context.Context, agent string) error {
	d.setup.System = conformance.Without(d.setup.System, agent)
	return d.call(ctx, http.MethodDelete, fmt.Sprintf("/agents/%d", d.agents[agent]), nil, nil)
}

// until repeats something while the server starts.
func (d *Driver) until(ctx context.Context, f func() error) error {
	for {
		err := f()
		if err == nil {
			return nil
		}
		select {
		case <-d.done:
			return fmt.Errorf("Apteva stopped: %w", err)
		case <-ctx.Done():
			return fmt.Errorf("Apteva is not ready: %w", err)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (d *Driver) deploy(ctx context.Context, system []byte) error {
	account := obj{"email": "owner@example.test", "password": rand.Text()}
	var status struct {
		Project string `json:"project_id"`
	}
	connect := func(slug, name, auth string, credentials obj, tools bool) error {
		return d.call(ctx, http.MethodPost, "/connections", obj{"source": "local", "app_slug": slug, "name": name, "auth_type": auth, "project_id": status.Project, "auto_mcp": tools, "credentials": credentials}, nil)
	}
	if err := errors.Join(d.call(ctx, http.MethodPost, "/auth/register", account, nil), d.call(ctx, http.MethodPost, "/auth/login", account, nil), d.call(ctx, http.MethodGet, "/auth/onboarding/status", nil, &status)); err != nil {
		return err
	}
	d.system = "/projects/" + url.PathEscape(status.Project) + "/system"
	seen := map[string]bool{}
	for _, m := range d.setup.Local.Models {
		if m.URL != "" && !seen[m.URL] {
			seen[m.URL] = true
			key := "none"
			if m.KeyEnv != "" {
				key = cmp.Or(os.Getenv(m.KeyEnv), "test")
			}
			if err := connect(local, "Models", "api_key", obj{"api_key": key, "base_url": m.URL}, false); err != nil {
				return err
			}
		}
	}
	for k, b := range d.setup.Local.Capabilities {
		if b.MCP == nil {
			continue
		}
		auth, credentials := "none", obj{}
		if b.MCP.TokenEnv != "" {
			auth, credentials["token"] = "bearer", os.Getenv(b.MCP.TokenEnv)
		}
		if err := connect(slug(k), slug(k), auth, credentials, true); err != nil {
			return err
		}
	}
	if err := d.call(ctx, http.MethodPost, "/auth/onboarding/complete", obj{"interface_level": "business"}, nil); err != nil {
		return err
	}
	if d.setup.Full {
		if err := d.warm(ctx, status.Project); err != nil {
			return err
		}
	}
	d.project = status.Project
	if err := d.apply(ctx, system); err != nil {
		return err
	}
	on, err := d.status(ctx)
	if err != nil {
		return err
	}
	for k := range d.setup.System.Agents {
		if !on[d.agents[k]] {
			if err := d.Start(ctx, k); err != nil {
				return err
			}
		}
	}
	return d.running(ctx)
}

// apply makes the system what the document says.
func (d *Driver) apply(ctx context.Context, system []byte) error {
	in := obj{"document": string(system)}
	var plan struct {
		Base     int
		Plan     string
		Problems []string
	}
	if err := d.call(ctx, http.MethodPost, d.system+"/diff", in, &plan); err != nil {
		return err
	}
	if len(plan.Problems) > 0 {
		return errors.New(strings.Join(plan.Problems, "\n"))
	}
	in["base"], in["plan"] = plan.Base, plan.Plan
	var now struct {
		Agents map[string]int64 `json:"agent_ids"`
	}
	if err := d.call(ctx, http.MethodPost, d.system+"/apply", in, &now); err != nil {
		return err
	}
	d.agents = now.Agents
	return nil
}

// status says which agents run.
func (d *Driver) status(ctx context.Context) (map[int64]bool, error) {
	var list []struct {
		ID     int64
		Status string
	}
	err := d.call(ctx, http.MethodGet, "/agents?project_id="+url.QueryEscape(d.project), nil, &list)
	out := map[int64]bool{}
	for _, a := range list {
		out[a.ID] = a.Status == "running"
	}
	return out, err
}

// running waits until every agent runs that the test did not stop.
func (d *Driver) running(ctx context.Context) error {
	return d.until(ctx, func() error {
		on, err := d.status(ctx)
		for k := range d.setup.System.Agents {
			if !on[d.agents[k]] && !d.stopped[k] {
				err = errors.Join(err, fmt.Errorf("%s does not run", k))
			}
		}
		return err
	})
}

// warm runs an agent for a moment. A new server only gives agents memory once
// it has seen that its Core supports that.
func (d *Driver) warm(ctx context.Context, project string) error {
	var first struct {
		ID int64
	}
	if err := d.call(ctx, http.MethodPost, "/agents", obj{"name": "first", "directive": "Do nothing.", "project_id": project}, &first); err != nil {
		return err
	}
	if err := d.until(ctx, func() error {
		var levels struct {
			Supported bool
		}
		err := errors.Join(d.call(ctx, http.MethodGet, fmt.Sprintf("/agents/%d/memory-settings", first.ID), nil, nil), d.call(ctx, http.MethodGet, "/memory-levels", nil, &levels))
		if err == nil && !levels.Supported {
			err = errors.New("Core reports no memory")
		}
		return err
	}); err != nil {
		return err
	}
	return d.call(ctx, http.MethodDelete, fmt.Sprintf("/agents/%d", first.ID), nil, nil)
}

func (d *Driver) Close() error {
	if d.cmd == nil {
		return nil
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(20 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.done
	}
	// The agents run in the group of the server.
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGTERM)
	d.cmd = nil
	return nil
}

func (d *Driver) call(ctx context.Context, method, path string, in, out any) error {
	raw, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Setup-Token", d.token)
	res, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("Apteva: %s %s: %s %.400s", method, path, res.Status, body)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

func (d *Driver) Send(ctx context.Context, agent, text string) error {
	return d.call(ctx, http.MethodPost, fmt.Sprintf("%s/interactions?agent_id=%d", d.system, d.agents[agent]), obj{"action": "receive", "key": rand.Text(), "agent": agent, "message": text}, nil)
}
func (d *Driver) Stop(ctx context.Context, agent string) error { return d.power(ctx, agent, "stop") }
func (d *Driver) Start(ctx context.Context, agent string) error {
	return d.power(ctx, agent, "start")
}
func (d *Driver) power(ctx context.Context, agent, action string) error {
	d.stopped[agent] = action == "stop"
	return d.call(ctx, http.MethodPost, fmt.Sprintf("/agents/%d/%s", d.agents[agent], action), nil, nil)
}
func (d *Driver) Trigger(ctx context.Context, name string) error {
	err := d.call(ctx, http.MethodPost, d.system+"/schedules", obj{"trigger": name}, nil)
	if err != nil && strings.Contains(err.Error(), "the work of the time before is still open") {
		return nil // At its time, Apteva skips it without a word.
	}
	return err
}
func (d *Driver) Event(context.Context, spec.NewEvent) error { return conformance.ErrUnsupported }

type interaction struct {
	ID, Action, From, To, Message string
	Parent                        string `json:"parent_id"`
	User                          int64  `json:"user_id"`
	Approval                      *struct{ Capability, Tool string }
	App                           string
}

// requests are the questions that wait for the owner.
func (d *Driver) requests(ctx context.Context) ([]interaction, error) {
	var out struct{ Requests []interaction }
	err := d.call(ctx, http.MethodGet, d.system+"/requests", nil, &out)
	return out.Requests, err
}

func (d *Driver) Held(ctx context.Context) ([]conformance.Held, error) {
	list, err := d.requests(ctx)
	var out []conformance.Held
	for _, x := range list {
		if x.Approval == nil {
			continue
		}
		for k, c := range d.setup.System.Capabilities {
			for name := range c.Tools {
				if slug(k) == x.Approval.Capability && d.setup.Local.ToolName(k, name) == x.Approval.Tool {
					out = append(out, conformance.Held{ID: x.ID, Agent: x.From, Tool: name})
				}
			}
		}
	}
	return out, err
}
func (d *Driver) Decide(ctx context.Context, h conformance.Held, allow bool) error {
	return d.call(ctx, http.MethodPost, d.system+"/requests", obj{"id": h.ID, "decision": map[bool]string{true: "approve", false: "reject"}[allow]}, nil)
}
func (d *Driver) Answer(ctx context.Context, agent, text string) error {
	list, err := d.requests(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(x interaction) bool { return x.From == agent && x.Approval == nil })
	if i < 0 {
		return fmt.Errorf("%s asked nothing", agent)
	}
	return d.call(ctx, http.MethodPost, d.system+"/requests", obj{"id": list[i].ID, "message": text}, nil)
}

func (d *Driver) Seen(ctx context.Context) ([]conformance.Said, error) {
	var page struct{ Interactions []interaction }
	if err := d.call(ctx, http.MethodGet, d.system+"/interactions", nil, &page); err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, x := range page.Interactions {
		if x.Action == "receive" {
			mine[x.ID] = true
		}
	}
	var out []conformance.Said
	for _, x := range page.Interactions {
		if x.Approval == nil && (x.To == spec.Owner || x.Action == "reply" && mine[x.Parent]) {
			out = append(out, conformance.Said{Agent: x.From, Text: x.Message, Question: x.Action == "request"})
		}
	}
	return out, nil
}

func (d *Driver) Work(ctx context.Context) ([]conformance.Work, error) {
	var page struct {
		Items []struct {
			Owner, Title, Status string
			Data                 map[string]any
		}
	}
	err := d.call(ctx, http.MethodGet, d.system+"/work", nil, &page)
	var out []conformance.Work
	for _, x := range page.Items {
		out = append(out, conformance.Work{Agent: x.Owner, Title: x.Title, Status: x.Status, Data: x.Data})
	}
	return out, err
}

var identifier = regexp.MustCompile(`"id":\s*"([A-Za-z0-9_-]+)"`)

// message finds the id of the message with a text.
func message(p conformance.Prompt, text string) string {
	for _, s := range p.Messages {
		for _, part := range strings.Split(s, "[system interaction] ")[1:] {
			if id := identifier.FindStringSubmatch(part); id != nil && strings.Contains(part, text) {
				return id[1]
			}
		}
	}
	return ""
}

var waits = regexp.MustCompile(`needs the approval of the owner[^(]*\(request (\w+)\)`)

// decided plays the part of the model in an approval. Apteva ends a call that
// needs a decision, and tells the agent to repeat it after a yes.
func (d *Driver) decided(agent string, p conformance.Prompt) (next conformance.Native, wait bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	call, ok := d.asked[agent]
	if !ok {
		return next, false
	}
	all := strings.Join(p.Messages, "\n")
	ids := waits.FindAllStringSubmatch(all, -1)
	if ids == nil {
		delete(d.asked, agent)
		return next, false
	}
	for _, part := range strings.Split(all, "[system interaction] ")[1:] {
		body, _, _ := strings.Cut(part, "\n")
		if strings.Contains(body, ids[len(ids)-1][1]) && strings.Contains(body, `"decision"`) {
			delete(d.asked, agent)
			call.Again = true
			return call, strings.Contains(body, `"approve"`)
		}
	}
	return conformance.Native{Text: "I wait for the owner.", Again: true}, true
}

func (d *Driver) Native(agent string, a spec.Action, p conformance.Prompt) (conformance.Native, error) {
	if next, wait := d.decided(agent, p); wait {
		return next, nil
	}
	use := func(tool, to, text string, more obj) (conformance.Native, error) {
		args := obj{"key": rand.Text(), "message": text, "parent_id": message(p, p.Cause)}
		if to != "" {
			args["to"] = to
		}
		for k, v := range more {
			args[k] = v
		}
		return conformance.Native{Tool: "apteva-system_system_" + tool, Args: args}, nil
	}
	switch {
	case a.Reply != nil:
		outcome := map[bool]string{true: "failed", false: "completed"}[a.Reply.Failed]
		more := obj{"parent_id": message(p, p.Answers), "outcome": outcome}
		if a.Reply.Data != nil {
			more["data"] = a.Reply.Data
		}
		return use("reply", "", a.Reply.Message, more)
	case a.Send != nil:
		return use("send", a.Send.To, a.Send.Message, nil)
	case a.Request != nil:
		return use("request", a.Request.To, a.Request.Message, nil)
	case a.Delegate != nil:
		return use("delegate", a.Delegate.To, a.Delegate.Message, obj{"title": a.Delegate.Title})
	case a.Cancel != "":
		var page struct {
			Items []struct{ ID, Title string }
		}
		if err := d.call(context.Background(), http.MethodGet, d.system+"/work", nil, &page); err != nil {
			return conformance.Native{}, err
		}
		for _, x := range page.Items {
			if x.Title == a.Cancel {
				return conformance.Native{Tool: "apteva-system_system_work_update", Args: obj{"action": "cancel", "id": x.ID, "reason": "It is no longer needed."}}, nil
			}
		}
		return conformance.Native{}, fmt.Errorf("no work %q", a.Cancel)
	case a.AsOwner != nil:
		list, err := d.requests(context.Background())
		if err != nil {
			return conformance.Native{}, err
		}
		for _, x := range list {
			if x.From == a.AsOwner.To {
				return use("reply", "", a.AsOwner.Message, obj{"parent_id": x.ID, "outcome": "completed"})
			}
		}
		return conformance.Native{}, fmt.Errorf("%s asked nothing", a.AsOwner.To)
	case a.Call != nil:
		name := slug(a.Call.Capability) + "_" + d.setup.Local.ToolName(a.Call.Capability, a.Call.Tool)
		n := conformance.Native{Tool: name, Args: a.Call.Input}
		d.mu.Lock()
		d.asked[agent] = n
		d.mu.Unlock()
		return n, nil
	}
	return conformance.Native{}, errors.New("unknown action")
}
