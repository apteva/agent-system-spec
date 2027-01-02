package hermes

import (
	"bufio"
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

	local  spec.Local
	full   bool
	dir    string
	env    []string
	url    string // Of Hermes.
	tools  string // Of the bridge.
	cmd    *exec.Cmd
	done   chan struct{}
	server *http.Server

	mu   sync.Mutex
	runs map[bridge.Place]string // The run of each place that works now.
	// withdrawn lists the places that do not know yet why a held call ended.
	withdrawn map[bridge.Place]bool
}

// Start writes the files into dir and starts the system there. It never reads
// or changes the Hermes settings of the user.
func Start(ctx context.Context, command, dir string, sys spec.System, l spec.Local, env []string) (*Hermes, error) {
	return start(ctx, command, dir, sys, l, env, false)
}

func start(ctx context.Context, command, dir string, sys spec.System, l spec.Local, env []string, full bool) (*Hermes, error) {
	h := &Hermes{local: l, full: full, dir: dir, env: env, runs: map[bridge.Place]string{}, withdrawn: map[bridge.Place]bool{}}
	var err error
	if h.Bridge, err = bridge.New(sys, h, filepath.Join(dir, "bridge.json")); err != nil {
		return nil, err
	}
	sys = h.System() // Agents may have added others in an earlier run.
	out, err := compose(sys, l, full)
	if err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(sys.Agents))
	if full {
		if err := profiles(ctx, command, dir, h.home(), env, names, out); err != nil {
			return nil, err
		}
	}
	tools, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h.tools = "http://" + tools.Addr().String()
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
	for _, k := range names {
		out["profiles/"+k+"/.env"] = h.settings(sys, k)
	}
	if err := write(h.home(), out); err != nil {
		return nil, errors.Join(err, h.Close())
	}
	log, err := os.Create(filepath.Join(dir, "gateway.log"))
	if err != nil {
		return nil, errors.Join(err, h.Close())
	}
	h.cmd = exec.Command(command, "gateway", "run")
	h.cmd.Env = append(env, "HOME="+dir, "HERMES_HOME="+h.home(), "NO_COLOR=1")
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
	for _, k := range names {
		if err := h.serves(ctx, k, true); err != nil {
			return fail(err.Error())
		}
	}
	h.Run()
	return h, nil
}

func (h *Hermes) home() string { return filepath.Join(h.dir, "hermes") }

// key lets the bridge call an agent. It stays the same, because Hermes knows a
// message again only if it comes with the same key.
func (h *Hermes) key(agent string) string { return h.Token("hermes " + agent) }

// settings is the file with the secrets of one agent.
func (h *Hermes) settings(sys spec.System, k string) []byte {
	return fmt.Appendf(nil, "API_SERVER_KEY=%s\nAGENT_SYSTEM_BRIDGE_URL=%s\nAGENT_SYSTEM_BRIDGE_TOKEN=%s\n%s", h.key(k), h.tools, h.Token(k), secrets(sys.Agent(k), h.local, h.env))
}

func write(home string, files map[string][]byte) error {
	for name, b := range files {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// serves waits until Hermes answers for an agent, or no longer does.
func (h *Hermes) serves(ctx context.Context, agent string, want bool) error {
	for {
		err := h.call(ctx, agent, http.MethodGet, "/v1/models", "", nil, nil)
		if (err == nil) == want {
			return nil
		}
		select {
		case <-h.done:
			return errors.New("stopped")
		case <-ctx.Done():
			return fmt.Errorf("did not start or stop %s in time", agent)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Grow adds an agent while Hermes runs.
func (h *Hermes) Grow(ctx context.Context, sys spec.System, name string) error {
	out, err := profile(sys, h.local, name, h.full)
	if err != nil {
		return err
	}
	if h.full {
		if err := profiles(ctx, h.cmd.Path, h.dir, h.home(), h.env, []string{name}, out); err != nil {
			return err
		}
	}
	out["profiles/"+name+"/.env"] = h.settings(sys, name)
	if err := write(h.home(), out); err != nil {
		return err
	}
	h.rescan()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return h.serves(ctx, name, true)
}

// Shrink takes an agent out of the running Hermes, with its history.
func (h *Hermes) Shrink(_ context.Context, _ spec.System, name string) error {
	h.mu.Lock()
	runs := maps.Clone(h.runs)
	h.mu.Unlock()
	for at, id := range runs {
		if at.Agent == name {
			_ = h.call(context.Background(), name, http.MethodPost, "/v1/runs/"+id+"/stop", "", obj{}, nil)
		}
	}
	err := os.RemoveAll(filepath.Join(h.home(), "profiles", name))
	h.rescan()
	return err
}

// rescan makes Hermes look at the profiles now. Otherwise it does so every 30
// seconds.
func (h *Hermes) rescan() {
	file := filepath.Join(h.home(), "gateway.sock")
	if _, err := os.Stat(file); err != nil {
		b, err := os.ReadFile(file + ".path")
		if err != nil {
			return
		}
		file = strings.TrimSpace(string(b))
	}
	c, err := net.DialTimeout("unix", file, 2*time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(`{"verb": "rescan-profiles", "id": 1, "protocol": 1}` + "\n")); err == nil {
		_, _ = bufio.NewReader(c).ReadString('\n')
	}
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
	req.Header.Set("Authorization", "Bearer "+h.key(agent))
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
	Missed     string `json:"pending_steer"`
	Generation int    `json:"execution_generation"`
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

// got says whether the last message in the chat of the place is this one, or
// the request to go on with it.
func (h *Hermes) got(ctx context.Context, at bridge.Place, id, text string) (bool, error) {
	var page struct {
		Data []struct {
			Role    string
			Content any
		}
	}
	if err := h.call(ctx, at.Agent, http.MethodGet, "/api/sessions/"+h.Session(at)+"/messages?order=latest&limit=200", "", nil, &page); err != nil {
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
func (h *Hermes) Turn(ctx context.Context, at bridge.Place, id, text string) (bridge.Turn, error) {
	h.mu.Lock()
	if h.withdrawn[at] {
		text += why
		delete(h.withdrawn, at)
	}
	h.mu.Unlock()
	for try := 1; ; try++ {
		key := fmt.Sprintf("%s-%s-%d", at.Agent, id, try)
		if try > 1 {
			// A restart cut the run short. A second copy of the message would
			// make the agent begin again.
			seen, err := h.got(ctx, at, id, text)
			if err != nil {
				return bridge.Turn{}, err
			}
			if seen {
				key, text = key+"-on", goOn(id)
			}
		}
		var r run
		if err := h.call(ctx, at.Agent, http.MethodPost, "/v1/runs", key, obj{"input": text, "session_id": h.Session(at)}, &r); err != nil {
			return bridge.Turn{}, err
		}
		h.mu.Lock()
		h.runs[at] = r.RunID
		h.mu.Unlock()
		r, err := h.wait(ctx, at.Agent, r.RunID)
		h.mu.Lock()
		delete(h.runs, at)
		if strings.Contains(r.Missed, strings.TrimSpace(why)) {
			h.withdrawn[at] = true
		}
		h.mu.Unlock()
		turn := bridge.Turn{Text: r.Output, Tokens: r.Usage.Total, Missed: r.Missed}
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

const why = "\n\nThe tool call that waited for a decision was withdrawn because of this, not refused. If it is still needed afterwards, make it again."

// Interrupt shows an agent a text after its current tool call. A call that waits
// for a decision would hold it up, so it is withdrawn.
func (h *Hermes) Interrupt(ctx context.Context, at bridge.Place, text string) error {
	h.mu.Lock()
	id := h.runs[at]
	h.mu.Unlock()
	if id == "" {
		return errors.New("no run")
	}
	held, err := h.held(ctx, at, id)
	if err != nil {
		return err
	}
	for _, x := range held {
		// Hermes takes no text while a call waits.
		if h.decide(ctx, x, false) == nil {
			h.mu.Lock()
			h.withdrawn[at] = true
			h.mu.Unlock()
		}
	}
	h.mu.Lock()
	if h.withdrawn[at] {
		text += why
	}
	h.mu.Unlock()
	if err := h.call(ctx, at.Agent, http.MethodPost, "/v1/runs/"+id+"/steer", "", obj{"input": text}, nil); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.withdrawn, at)
	return nil
}

// Held is a tool call that waits for a person.
type Held struct {
	bridge.Place
	// Person is the address of the one who decides, next to the owner.
	Person           string
	Capability, Tool string
	Run, ID          string
	Generation       int
	Request          string
}

func (h *Hermes) Held(ctx context.Context) ([]Held, error) {
	h.mu.Lock()
	runs := maps.Clone(h.runs)
	h.mu.Unlock()
	var out []Held
	for at, id := range runs {
		list, err := h.held(ctx, at, id)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	slices.SortFunc(out, func(a, b Held) int { return strings.Compare(a.Agent+" "+a.ID, b.Agent+" "+b.ID) })
	return out, nil
}

func (h *Hermes) held(ctx context.Context, at bridge.Place, id string) (out []Held, err error) {
	var r run
	if err := h.call(ctx, at.Agent, http.MethodGet, "/v1/runs/"+id, "", nil, &r); err != nil {
		return nil, err
	}
	for _, c := range r.Controls {
		if c.Kind != "approval" {
			continue
		}
		x := Held{Place: at, Person: spec.Owner, Run: id, ID: c.ID, Generation: r.Generation, Request: c.Description}
		sys := h.System()
		for _, k := range sys.Agents[at.Agent].Capabilities {
			for name := range sys.Capabilities[k].Tools {
				if strings.Contains(x.Request, k+"."+name+" ") {
					x.Capability, x.Tool, x.Person = k, name, sys.Approver(at.Agent, k)
				}
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// Decide lets one held call run, or not. Only the person who approves this
// capability and the owner can.
func (h *Hermes) Decide(ctx context.Context, as string, x Held, allow bool) error {
	if as != spec.Owner && as != x.Person {
		return fmt.Errorf("%s does not decide this", as)
	}
	return h.decide(ctx, x, allow)
}
func (h *Hermes) decide(ctx context.Context, x Held, allow bool) error {
	choice := map[bool]string{true: "once", false: "deny"}[allow]
	return h.call(ctx, x.Agent, http.MethodPost, "/v1/runs/"+x.Run+"/approval", "", obj{"request_id": x.ID, "execution_generation": x.Generation, "choice": choice}, nil)
}
