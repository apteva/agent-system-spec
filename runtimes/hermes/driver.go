package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	spec "github.com/apteva/agent-system-spec"
	"github.com/apteva/agent-system-spec/bridge"
	"github.com/apteva/agent-system-spec/conformance"
)

// Driver starts a separate Hermes for each test.
type Driver struct {
	// Command is the Hermes program, by default "hermes".
	Command string

	setup conformance.Setup
	h     *Hermes
	held  map[string]Held
}

func (d *Driver) Runtime() spec.Runtime { return Runtime() }

func (d *Driver) Deploy(ctx context.Context, s conformance.Setup) (err error) {
	if d.Command == "" {
		d.Command = "hermes"
	}
	d.setup, d.held = s, map[string]Held{}
	return d.start(ctx)
}
func (d *Driver) start(ctx context.Context) (err error) {
	s := d.setup
	d.h, err = start(ctx, d.Command, s.Dir, s.System, s.Local, append(os.Environ(), "AGENT_SYSTEM_TEST_KEY=test"), s.Full)
	return err
}
func (d *Driver) Restart(ctx context.Context, off func() error) error {
	if err := errors.Join(d.Close(), off()); err != nil {
		return err
	}
	return d.start(ctx)
}
func (d *Driver) Remove(ctx context.Context, agent string) error {
	return d.Restart(ctx, func() error {
		d.setup.System = d.setup.System.Without(agent)
		return nil
	})
}
func (d *Driver) Close() error {
	if d.h == nil {
		return nil
	}
	return d.h.Close()
}

func (d *Driver) Send(_ context.Context, m spec.Message) error {
	return d.h.Message(m.To, m.Conversation, m.Message)
}
func (d *Driver) Answer(_ context.Context, as string, m spec.Message) error {
	for _, x := range d.h.Said() {
		if x.Agent == m.To && x.Conversation == m.Conversation && x.Open {
			return d.h.Reply(as, x.ID, m.Message)
		}
	}
	return fmt.Errorf("%s has no open question", m.To)
}
func (d *Driver) Stop(_ context.Context, agent string) error   { return d.h.SetStopped(agent, true) }
func (d *Driver) Start(_ context.Context, agent string) error  { return d.h.SetStopped(agent, false) }
func (d *Driver) Trigger(_ context.Context, name string) error { return d.h.Trigger(name) }
func (d *Driver) Event(_ context.Context, e spec.NewEvent) error {
	// An event that lacks its conversation is refused. The owner is told.
	_ = d.h.Event(e)
	return nil
}

func (d *Driver) Held(ctx context.Context) ([]conformance.Held, error) {
	list, err := d.h.Held(ctx)
	var out []conformance.Held
	for _, x := range list {
		d.held[x.ID] = x
		out = append(out, conformance.Held{ID: x.ID, Agent: x.Agent, Tool: x.Tool, Conversation: x.Conversation})
	}
	return out, err
}
func (d *Driver) Decide(ctx context.Context, as string, h conformance.Held, allow bool) error {
	return d.h.Decide(ctx, as, d.held[h.ID], allow)
}

func (d *Driver) Seen(context.Context) ([]conformance.Said, error) {
	var out []conformance.Said
	for _, x := range d.h.Said() {
		out = append(out, conformance.Said{Agent: x.Agent, Text: x.Text, Person: x.To, Conversation: x.Conversation, Question: x.Question})
	}
	return out, nil
}
func (d *Driver) Work(context.Context) ([]conformance.Work, error) {
	var out []conformance.Work
	for _, x := range d.h.Work() {
		out = append(out, conformance.Work{Agent: x.To, Title: x.Title, Status: x.Status, Data: x.Result})
	}
	return out, nil
}

func outgoing(x spec.Outgoing) map[string]any {
	args := map[string]any{"to": x.To, "message": x.Message}
	if x.Title != "" {
		args["title"] = x.Title
	}
	if x.Urgent {
		args["urgent"] = true
	}
	if x.Expires != "" {
		args["expires"] = x.Expires
	}
	return args
}

var waiting = regexp.MustCompile(`with the tool .reply. and message_id (m\d+)`)

func (d *Driver) Native(_ string, a spec.Action, p conformance.Prompt) (conformance.Native, error) {
	use := func(tool string, args map[string]any) (conformance.Native, error) {
		return conformance.Native{Tool: "mcp__" + server + "__" + tool, Args: args}, nil
	}
	switch {
	case a.Reply != nil:
		for _, text := range p.Messages {
			if id := waiting.FindStringSubmatch(text); id != nil && strings.Contains(text, p.Answers) {
				args := map[string]any{"message_id": id[1], "message": a.Reply.Message}
				if a.Reply.Failed {
					args["failed"] = true
				}
				if len(a.Reply.Data) > 0 {
					args["data"] = a.Reply.Data
				}
				return use("reply", args)
			}
		}
		return conformance.Native{Text: a.Reply.Message}, nil
	case a.Send != nil:
		return use("send_message", outgoing(*a.Send))
	case a.Request != nil:
		return use("ask", outgoing(*a.Request))
	case a.Delegate != nil:
		return use("hand_over", outgoing(*a.Delegate))
	case a.Add != nil:
		args := map[string]any{"name": a.Add.Name}
		for k, v := range map[string]string{"kind": a.Add.Agent, "about": a.Add.About, "instructions": a.Add.Instructions} {
			if v != "" {
				args[k] = v
			}
		}
		if len(a.Add.Capabilities) > 0 {
			args["capabilities"] = a.Add.Capabilities
		}
		return use("add_agent", args)
	case a.Drop != "":
		return use("remove_agent", map[string]any{"name": a.Drop})
	case a.Cancel != "":
		for _, m := range d.h.Work() {
			if m.Title == a.Cancel {
				return use("cancel", map[string]any{"message_id": m.ID})
			}
		}
		return conformance.Native{}, fmt.Errorf("no work %q", a.Cancel)
	case a.AsOwner != nil:
		// The tool reply is the only one that answers anything.
		id := "m1"
		for _, x := range d.h.Said() {
			if x.Agent == a.AsOwner.To && x.Open {
				id = x.Cause
			}
		}
		for _, x := range d.held {
			if x.Agent == a.AsOwner.To {
				id = x.ID
			}
		}
		return use("reply", map[string]any{"message_id": id, "message": a.AsOwner.Message})
	case a.Call != nil:
		name, err := toolName(a.Call.Capability, d.setup.Local.ToolName(a.Call.Capability, a.Call.Tool))
		return conformance.Native{Tool: name, Args: a.Call.Input}, err
	}
	b, _ := json.Marshal(a)
	return conformance.Native{}, fmt.Errorf("unknown action %s", b)
}

var _ interface {
	bridge.Host
	bridge.Interrupter
	bridge.Grower
} = (*Hermes)(nil)
