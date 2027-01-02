// Package conformance tests any runtime against SPEC.md. It plays the model
// and the tools itself, so it sees what an agent really received and called.
package conformance

import (
	"context"
	"errors"

	spec "github.com/apteva/agent-system-spec"
)

// ErrUnsupported says that a runtime has no such function.
var ErrUnsupported = errors.New("the runtime cannot do this")

// Driver connects one runtime to the tests. A new runtime implements it.
type Driver interface {
	// Runtime is the statement that the tests check.
	Runtime() spec.Runtime
	// Deploy starts the system and returns once it can receive messages.
	Deploy(context.Context, Setup) error
	Close() error

	// Send delivers what somebody writes to an agent: the owner, or in a named
	// conversation anybody.
	Send(ctx context.Context, m spec.Message) error
	// Stop and Start switch one agent. A runtime that has no stopped agents
	// returns ErrUnsupported.
	Stop(ctx context.Context, agent string) error
	Start(ctx context.Context, agent string) error
	// Restart stops the whole runtime, calls off while nothing runs, and starts
	// it again with everything it has stored.
	Restart(ctx context.Context, off func() error) error
	// Remove takes an agent out of the running system.
	Remove(ctx context.Context, agent string) error
	// Trigger runs a schedule now, the same way as at its time.
	Trigger(ctx context.Context, name string) error
	// Event tells the runtime that something happened outside. An event that the
	// runtime refuses to use is no error.
	Event(ctx context.Context, e spec.NewEvent) error

	// Held lists tool calls that wait for a person.
	Held(context.Context) ([]Held, error)
	// Decide and Answer return an error if this person may not do it.
	Decide(ctx context.Context, as string, h Held, allow bool) error
	// Seen lists what agents and the runtime told and asked people.
	Seen(context.Context) ([]Said, error)
	// Answer replies to the oldest open question of the agent in a conversation.
	Answer(ctx context.Context, as string, m spec.Message) error
	Work(context.Context) ([]Work, error)

	// Native turns an action into the tool call that a model on this runtime
	// would make. Without a tool, the text ends the turn. The action is empty
	// when the script has nothing to do. ErrUnsupported says that no model on
	// this runtime can do it.
	Native(agent string, a spec.Action, p Prompt) (Native, error)
}

// Setup is one system on one runtime. Dir is an empty folder for this run.
type Setup struct {
	System spec.System
	Local  spec.Local
	Dir    string
	// Full leaves the runtime as somebody would install it: with its own tools,
	// memory and defaults next to what the system lists.
	Full bool
	// ToolsURL answers POST {ToolsURL}/{capability}/{tool} for a runtime that
	// connects tools over plain HTTP. The local file has the MCP addresses.
	ToolsURL string
}
type Held struct{ ID, Agent, Tool, Conversation string }
type Said struct {
	Agent, Text string
	// Person is an address such as @owner.
	Person, Conversation string
	Question             bool
}
type Work struct {
	Agent, Title, Status string
	Data                 map[string]any
}
type Native struct {
	Tool string
	Args map[string]any
	Text string
	// Again says that this step comes before the action, for example a call
	// that a decision of the owner has allowed now. The model gets the action
	// again next time.
	Again bool
}

// Prompt is what the model saw when it decided.
type Prompt struct {
	// Cause is the text that the decision reacts to, and Answers the text of
	// the message that a reply is for.
	Cause, Answers string
	// Messages holds everything but the instructions, oldest first.
	Messages []string
	// Tools are the names that the runtime offered.
	Tools []string
}
