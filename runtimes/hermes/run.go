package hermes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	spec "github.com/apteva/agent-system-spec"
	"github.com/apteva/agent-system-spec/bridge"
)

// Hermes is one running system: a Hermes gateway and the bridge next to it.
type Hermes struct {
	*bridge.Bridge

	url    string
	keys   map[string]string
	cmd    *exec.Cmd
	done   chan struct{}
	server *http.Server

	mu   sync.Mutex
	runs map[string]string // The run of each agent that works now.
}

// Start writes the files into dir and starts the system there. It never reads
// or changes the Hermes settings of the user.
func Start(ctx context.Context, command, dir string, sys spec.System, l spec.Local, env []string) (*Hermes, error) {
	return start(ctx, command, dir, sys, l, env, false)
}

func start(ctx context.Context, command, dir string, sys spec.System, l spec.Local, env []string, full bool) (*Hermes, error) {
	out, err := compose(sys, l, full)
	if err != nil {
		return nil, err
	}
	home := filepath.Join(dir, "hermes")
	if full {
		if err := profiles(ctx, command, dir, home, env, slices.Sorted(maps.Keys(sys.Agents)), out); err != nil {
			return nil, err
		}
	}
	h := &Hermes{keys: map[string]string{}, runs: map[string]string{}}
	if h.Bridge, err = bridge.New(sys, h, filepath.Join(dir, "bridge.json")); err != nil {
		return nil, err
	}
	tools, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h.server = &http.Server{Handler: h.Bridge, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = h.server.Serve(tools) }()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.Join(err, h.Close())
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	h.url = fmt.Sprintf("http://127.0.0.1:%d", port)
	out[".env"] = fmt.Appendf(nil, "API_SERVER_ENABLED=true\nAPI_SERVER_PORT=%d\nAPI_SERVER_KEY=%s\n", port, rand.Text())
	for _, k := range slices.Sorted(maps.Keys(sys.Agents)) {
		// Hermes knows a message again only if it comes with the same key.
		h.keys[k] = h.Token("hermes " + k)
		out["profiles/"+k+"/.env"] = fmt.Appendf(nil, "API_SERVER_KEY=%s\nAGENT_SYSTEM_BRIDGE_URL=http://%s\nAGENT_SYSTEM_BRIDGE_TOKEN=%s\n%s", h.keys[k], tools.Addr(), h.Token(k), secrets(sys.Agent(k), l, env))
	}
	for name, b := range out {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, errors.Join(err, h.Close())
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return nil, errors.Join(err, h.Close())
		}
	}
	log, err := os.Create(filepath.Join(dir, "gateway.log"))
	if err != nil {
		return nil, errors.Join(err, h.Close())
	}
	h.cmd = exec.Command(command, "gateway", "run")
	h.cmd.Env = append(env, "HOME="+dir, "HERMES_HOME="+home, "NO_COLOR=1")
	h.cmd.Dir, h.cmd.Stdout, h.cmd.Stderr = dir, log, log
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := h.cmd.Start(); err != nil {
		h.cmd = nil
		return nil, errors.Join(err, h.Close())
	}
	h.done = make(chan struct{})
	go func() { _ = h.cmd.Wait(); _ = log.Close(); close(h.done) }()
	fail := func(why string) (*Hermes, error) {
		b, _ := os.ReadFile(log.Name())
		return nil, errors.Join(fmt.Errorf("Hermes %s\n%s", why, b[max(0, len(b)-2000):]), h.Close())
	}
	for k := range h.keys {
		for h.call(ctx, k, http.MethodGet, "/v1/models", "", nil, nil) != nil {
			select {
			case <-h.done:
				return fail("stopped")
			case <-ctx.Done():
				return fail("did not start")
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	h.Run()
	return h, nil
}

// profiles lets Hermes make the profiles itself, with its skills and default
// plugins, and adds what the system needs to their settings.
func profiles(ctx context.Context, command, dir, home string, env []string, names []string, out map[string][]byte) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	for _, k := range names {
		// A profile that is there already saves the download of the plugins.
		if _, err := os.Stat(filepath.Join(home, "profiles", k, "config.yaml")); err != nil {
			cmd := exec.CommandContext(ctx, command, "profile", "create", k, "--no-alias")
			cmd.Env, cmd.Dir = append(env, "HOME="+dir, "HERMES_HOME="+home, "NO_COLOR=1"), dir
			if b, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("Hermes made no profile for %s: %w\n%s", k, err, b)
			}
		}
		name := "profiles/" + k + "/config.yaml"
		b, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			return err
		}
		var config, own obj
		if err := errors.Join(yaml.Unmarshal(b, &config), json.Unmarshal(out[name], &own)); err != nil {
			return err
		}
		if p, ok := config["plugins"].(obj); ok {
			if more, ok := p["enabled"].([]any); ok {
				q := own["plugins"].(obj)
				q["enabled"] = append(q["enabled"].([]any), more...)
			}
		}
		maps.Copy(config, own)
		if out[name], err = json.MarshalIndent(config, "", "  "); err != nil {
			return err
		}
	}
	return nil
}

// secrets lists the variables that the files of one agent name. Hermes gives
// a profile only the variables of its own file.
func secrets(a spec.Agent, l spec.Local, env []string) string {
	names := []string{}
	for k, m := range l.Models {
		if k == a.Model || k == spec.DefaultModel && a.Model == "" {
			names = append(names, m.KeyEnv)
		}
	}
	for _, c := range a.Capabilities {
		if m := l.Capabilities[c].MCP; m != nil {
			names = append(append(names, m.TokenEnv), m.Env...)
		}
	}
	var out strings.Builder
	for _, x := range env {
		if k, v, _ := strings.Cut(x, "="); slices.Contains(names, k) && !strings.ContainsAny(v, "\r\n") {
			fmt.Fprintf(&out, "%s='%s'\n", k, strings.ReplaceAll(v, "'", `\'`))
		}
	}
	return out.String()
}

// Close stops the system. Open work goes on after the next start in this folder.
func (h *Hermes) Close() error {
	h.Bridge.Close()
	if h.cmd != nil {
		_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
			<-h.done
		}
	}
	return h.server.Close()
}

func (h *Hermes) call(ctx context.Context, agent, method, path, id string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, method, h.url+"/p/"+agent+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.keys[agent])
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.Header.Set("Idempotency-Key", id)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("Hermes: %s %s: %s %.300s", method, path, res.Status, raw)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type run struct {
	RunID      string `json:"run_id"`
	Status     string
	Output     string
	Error      any
	Generation int `json:"execution_generation"`
	Usage      struct {
		Total int `json:"total_tokens"`
	}
	Controls []struct {
		ID          string `json:"prompt_id"`
		Kind        string
		Description string
	} `json:"pending_controls"`
}

// goOn stands for a message that the agent already has.
func goOn(id string) string {
	return fmt.Sprintf("The system was restarted while you worked on the last message (%s). The chat shows what you have done. Do not do any of it again. If something is missing, finish it now.", id)
}

// got says whether the last message in the chat of the agent is this one, or
// the request to go on with it.
func (h *Hermes) got(ctx context.Context, agent, id, text string) (bool, error) {
	var page struct {
		Data []struct {
			Role    string
			Content any
		}
	}
	if err := h.call(ctx, agent, http.MethodGet, "/api/sessions/agent-"+agent+"/messages?order=latest&limit=200", "", nil, &page); err != nil {
		if strings.Contains(err.Error(), ": 404 ") {
			return false, nil // The run was cut short before the chat began.
		}
		return false, err
	}
	last := ""
	for _, m := range page.Data {
		if s, ok := m.Content.(string); ok && m.Role == "user" {
			last = s
		}
	}
	return strings.Contains(last, text) || strings.Contains(last, goOn(id)), nil
}

// Turn runs an agent on a message. The key makes a second call with the same
// id return the first run.
func (h *Hermes) Turn(ctx context.Context, agent, id, text string) (bridge.Turn, error) {
	for try := 1; ; try++ {
		key := fmt.Sprintf("%s-%s-%d", agent, id, try)
		if try > 1 {
			// A restart cut the run short. A second copy of the message would
			// make the agent begin again.
			seen, err := h.got(ctx, agent, id, text)
			if err != nil {
				return bridge.Turn{}, err
			}
			if seen {
				key, text = key+"-on", goOn(id)
			}
		}
		var r run
		if err := h.call(ctx, agent, http.MethodPost, "/v1/runs", key, obj{"input": text, "session_id": "agent-" + agent}, &r); err != nil {
			return bridge.Turn{}, err
		}
		h.mu.Lock()
		h.runs[agent] = r.RunID
		h.mu.Unlock()
		r, err := h.wait(ctx, agent, r.RunID)
		h.mu.Lock()
		delete(h.runs, agent)
		h.mu.Unlock()
		turn := bridge.Turn{Text: r.Output, Tokens: r.Usage.Total}
		switch {
		case err != nil:
			return turn, err
		case r.Status == "completed":
			return turn, nil
		case r.Status != "failed" && try < 3:
			continue
		}
		return turn, fmt.Errorf("%w: %s %v", bridge.ErrFailed, r.Status, r.Error)
	}
}

func (h *Hermes) wait(ctx context.Context, agent, id string) (r run, err error) {
	for {
		if err := h.call(ctx, agent, http.MethodGet, "/v1/runs/"+id, "", nil, &r); err != nil {
			return r, err
		}
		if slices.Contains([]string{"completed", "failed", "cancelled", "interrupted"}, r.Status) {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Held is a tool call that waits for the owner.
type Held struct {
	Agent, Run, ID string
	Generation     int
	Request        string
}

func (h *Hermes) Held(ctx context.Context) ([]Held, error) {
	h.mu.Lock()
	runs := maps.Clone(h.runs)
	h.mu.Unlock()
	var out []Held
	for _, k := range slices.Sorted(maps.Keys(runs)) {
		var r run
		if err := h.call(ctx, k, http.MethodGet, "/v1/runs/"+runs[k], "", nil, &r); err != nil {
			return nil, err
		}
		for _, c := range r.Controls {
			if c.Kind == "approval" {
				out = append(out, Held{k, runs[k], c.ID, r.Generation, c.Description})
			}
		}
	}
	return out, nil
}

// Decide lets one held call run, or not.
func (h *Hermes) Decide(ctx context.Context, x Held, allow bool) error {
	choice := map[bool]string{true: "once", false: "deny"}[allow]
	return h.call(ctx, x.Agent, http.MethodPost, "/v1/runs/"+x.Run+"/approval", "", obj{"request_id": x.ID, "execution_generation": x.Generation, "choice": choice}, nil)
}
