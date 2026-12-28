# Agent System Spec

The Open Agent System Specification is a file format for agents that work together over time, independent of the runtime that runs them. One file holds the agents, whom they may contact, what they may use, what starts them and what they may spend.

> Early draft. Anything may still change.

- [SPEC.md](SPEC.md): the format and the behavior that every runtime must follow
- [examples](examples): a minimal system, an office and a customer desk that uses every part
- [conformance](conformance): tests that any runtime can run
- [runtimes](runtimes): adapters, each with a statement of what it supports
- [bridge](bridge): messages, work, schedules and budgets for runtimes that have none between agents

| | [OpenClaw](runtimes/openclaw/runtime.yaml) | [Hermes](runtimes/hermes/runtime.yaml) | [Apteva](runtimes/apteva/runtime.yaml) |
|---|---|---|---|
| Messages, work, results | yes | with the bridge | yes |
| Tools with allow, ask and deny | yes, with a plugin | yes, with a plugin | yes |
| Schedules | approximate | with the bridge | yes |
| Event triggers | no | with the bridge | no |
| Token budgets | no | with the bridge | yes |
| Endless talk is stopped | yes, with a plugin | with the bridge | yes |
| Questions to the owner stay open | no | with the bridge | yes |

None of the adapters supports cost budgets, skills or adding agents yet. `agent-system compare` says so before a deployment.

```yaml
apiVersion: agent-system-spec/v1alpha1
kind: System
name: Office
agents:
  manager:
    instructions: Hand every document request to the file manager.
    communication: {delegate: [file-manager]}
  file-manager:
    instructions: Keep the documents in order.
    capabilities: [files]
    permissions: {files: {ask: [delete_document]}}
capabilities:
  files:
    tools:
      update_document: {description: Create or replace one document}
      delete_document: {description: Delete one document for good}
```

## Command line

```sh
go run ./cmd/agent-system check examples/office.system.yaml examples/office.quality.yaml
go run ./cmd/agent-system compare examples/office.system.yaml examples/office.local.yaml runtimes/openclaw/runtime.yaml
go run ./cmd/agent-system test -runtime openclaw                               # the specification
go run ./cmd/agent-system test -runtime openclaw examples/office.system.yaml   # one system
```

`-runtime` is `openclaw`, `hermes` or `apteva`. The tests start their own copy of the runtime in a new folder and need no model and no account. Name its program with `-command` if it is not on the path. On a busy computer, add `-slow 3`.

To let a real model decide instead of the script, name one that speaks the OpenAI chat completions protocol. The tools still give made-up answers. The key stays in the test kit, the runtime never gets it:

```sh
AGENT_SYSTEM_MODEL_KEY=... go run ./cmd/agent-system test -runtime openclaw -model NAME -model-url https://example.com/v1 -slow 4 examples/office.system.yaml
```

With a real model, the result also says how many calls and tokens it took, until the agents are quiet.

The runtime normally gets only what the system lists. With `-full` it stays as somebody would install it, with its own tools, skills and memory. Use this to compare runtimes with each other: it does not test the rules. An agent may then have a terminal, so run it in a virtual machine or container, and give the key with `-model-key-stdin`:

```sh
printf %s "$KEY" | agent-system test -runtime hermes -full -model-key-stdin -model NAME -model-url https://example.com/v1 -slow 4 examples/office.system.yaml
```

`compare` says what a runtime cannot do for a system before anything is installed.

## Use it in code

Go reads and checks everything. TypeScript checks the same documents. Both use the files in `examples` and `testdata`. The JSON schemas in `schema` and the TypeScript types come from the Go types: `go run ./cmd/schema`.

## Add a runtime

Implement the `Driver` interface in [conformance/driver.go](conformance/driver.go), write a `runtime.yaml` and run the tests. Claim `exact` only for what passes.

## Development

```sh
bun install --frozen-lockfile
go test ./... && bun test
```

## License

[Apache 2.0](LICENSE)
