# Agent System Specification

`agentsystem/v1alpha1` is a portable description of a team of agents. A system is one YAML or JSON document. The [minimal example](examples/minimal.agents.yaml) needs no add-ons. The [office example](examples/office.agents.yaml) describes a manager and a file manager, with a deployment binding for Storage.

```yaml
apiVersion: agentsystem/v1alpha1
kind: System
name: Support
agents:
  coordinator:
    name: Coordinator
    instructions: Route requests to the right specialist.
    communication:
      delegate: [researcher]
  researcher:
    instructions: Research each request and cite the source.
```

## Semantics

- The required fields are `apiVersion`, `kind`, `name` and `agents`. An empty agent map is valid. Map keys are stable references with up to 96 lowercase ASCII letters, numbers, underscores and hyphens, beginning with a letter. A display name can change independently.
- An agent supplies instructions directly or through one template. Agent values override template instructions, mode, proactivity, memory, model and reasoning. `memory` is a level only. Remembered content is private and never part of a definition. Identity, capability grants, communication, permissions and creation rules are always explicit on the agent. Templates cannot extend templates.
- Address any agent by key. Optional `interfaces` provide stable names for externally published routes. `groups` describe membership. `communication` lists directed send, request and delegation relationships. `creation` lists allowed templates and a child count. These declarations describe intent. Check the implementing runtime for enforcement.
- `capabilities` name the apps and connections a team depends on. Attaching one gives an agent its whole tool surface. Per-agent `permissions` attach a default effect and an ordered list of effect, permission and resource rules to a capability.
- `policies` describe the communication default, agent count and creation depth. `bindings` map aliases to local provider and model names or scoped app and connection references. An abstract document can omit deployment bindings. Deployment requires local resolution.
- A permission rule has the effect `allow`, `ask` or `deny`. Deny wins over ask, and ask wins over allow. `ask` holds one exact call back until the project owner approves it. A `default` of `ask` leaves tools that only read alone. The built-in permission `tool` takes a tool name as its resource, where `*` matches any text.
- `triggers` start an agent when an app or connection reports an event. Each names an agent, a capability, 1 to 64 `events` and optional `match` values. `paused` keeps a trigger without using it. A trigger never changes an agent's proactivity. Omitting the field keeps the triggers a deployment already has.
- A trigger can have a `schedule` instead of an event. It sends its `message` to the agent every `hour`, `day`, `week` (`on` lists weekdays) or `month` (`day`), `at` a local time in `timezone` (UTC by default). It needs no app. With a `title` each message is a work item, and a time is skipped while the work item of the time before is open. Times missed while the host was off count once.
- `budget` on an agent or under `policies` limits `cost_usd`, `tokens` or both per `day` or `month`, in UTC. Reaching a budget pauses new work and asks the owner. It never interrupts a call. Subscriptions report no cost, so limit their tokens.
- Keep secrets out of instructions, descriptions and names. The format has no credential field. Runtime state, message history and authentication material stay in the host.

## Validation

The [JSON schema](system.schema.json) covers the structure. Use the Go or TypeScript parser to also validate references. Each parser accepts a single document up to 2 MiB. Duplicate keys, aliases, anchors, explicit tags and unknown fields are rejected. Quote strings that resemble numbers, dates or booleans.

```go
system, err := agentsystem.Parse(data)
if err != nil {
    return err
}
agent := system.Resolve("coordinator")
```

```ts
import { parseSystem, serializeSystem } from "./index"
const system = parseSystem(await Bun.file("examples/office.agents.yaml").text())
const yaml = serializeSystem(system)
```

## Communication semantics

Every agent can receive authorized input and reply. Peer permissions are independent. Groups alone just describe membership. Every scenario input names its own destination. The Go and TypeScript APIs expose `CommunicationEnabled` / `communicationEnabled` and `CanInitiate` / `canInitiate` for live and simulated participants.

The default is deny. Each directed `send`, `request` and `delegate` list permits that action independently. `policies.communication: allow` opens these actions between distinct, known agents. Publishing to a named group requires send permission for every member except the publisher. Membership never grants additional access.

A request or delegation expects one explicit reply. Only the recipient can answer the original interaction. An answer conveys a completed or failed outcome. A message can carry files, and only the agents of that exchange get access to them. It grants no further access. A runtime should preserve the initiating thread and trace, enforce project boundaries and deduplicate retries. A message to a stopped agent waits and is delivered once the agent runs again. An answer completes the exchange as soon as it is recorded, also when the requester is stopped. A runtime should stop agents that keep each other busy, and ask the owner whether they may go on. `@owner` is the project owner as the recipient of a request. Every agent can ask the owner. A runtime may let apps ask too, and only a signed-in owner can answer. A held tool call is such a request too, and its approval counts once, for the same arguments. A delegation is a work item. It can have a title and a deadline, wait for a reason until a time, or be cancelled by its requester. The agent that does it can report progress. An agent can also accept work that it agreed to in a conversation. A successful transport receipt by itself says nothing about whether the work succeeded. External input addresses exactly one agent or a named interface. The runtime authenticates the source.

## Development

Run `bun install --frozen-lockfile` and `bun run test`. Both validators exercise the same valid and invalid fixtures. `bun run generate` regenerates the JSON Schema and TypeScript types from the Go declarations. The current Apteva SDK bundles identical copies of `system.go`, `communication.go`, `scenario.go`, `evaluation.go`, `evolution.go` and `limits.go` so both repositories can build independently before the first published tag. Use `cmp system.go /path/to/app-sdk/agentsystem/system.go` and repeat for the other five files when updating the SDK.


## Scenarios

Place named scenarios under `scenarios` in the definition or use a standalone document. See [the review scenario](examples/review.scenario.yaml) with [the office definition](examples/office.agents.yaml). Go provides `system.ParseScenario(data)`. TypeScript provides `parseScenario(system, source)`.

- `input` starts the scenario. An optional `timeline` supplies up to 63 further inputs in order. Each targets an explicit `agent` or a named `interface`. Set `after` to advance the simulation clock before delivery. See [the event and follow-up example](examples/events.scenario.yaml).
- `kind` defaults to `message`. A `failure` supplies a failure notice in `message`. A failed tool is modeled separately with `mocks.fail`.
- `app_event`, `integration_event` and `webhook` use a `source`, concrete `topic` and optional object `payload`. Test delivery through a matching subscription to the selected agent. `schedule`, `activation` and `api` describe a named trigger or operation in `topic` and optional data in `payload`. A `schedule` whose topic is a time trigger of the definition delivers the message of that trigger. Without `after` the clock moves to its next time. These inputs represent deliveries, never external calls or registration requests.
- `agent_message` uses `from` and `message` with the system's request permission. Set `one_way` to true to use send permission. For any one-way input, verify effects without requiring a reply.
- A follow-up `approval` requires a pending simulated approval for the same agent and tool named in `topic`. Set `decision` to `approve` or `reject`. No real permission changes.
- A follow-up `answer` replies to the oldest open question that its agent sent to `@owner`. An `approval` also decides a tool call that a permission rule holds back.
- `after_input` assigns a script step to a one-based input number, defaulting to 1. Steps run in nondecreasing input order. Omitting `parent` uses the latest delivery to the actor. Model runs consume the same timeline independently of the script.
- `observed` checks an `action` after a particular `after_input` and before the next input. Filter by `agent`, `tool` for tool actions, or a positive `within` duration. The clock advances explicitly in scripted runs. Model runs also count elapsed execution time.
- `scope.agents` or `scope.group` restricts the active set. `scope.substitutes` supplies ordered replies for named peers. Communication still follows the definition.
- `script` steps use `send`, `publish`, `request`, `delegate`, `reply`, `approval`, `tool`, `advance`, `wait`, `cancel`, `accept` or `progress`. A delegation can carry `title` and `due`. `wait` and `cancel` need a `parent` and a reason in `message`, and `wait` can end at `until`. `accept` records work with a `title`. `progress` adds an update to the work in `parent`, and a `work` check can look for its text with `progress`. A step that sends a message can carry small `files`, each with a `name` and optional `text`. So can a `message` or `agent_message` input. Reference previous message IDs with `parent`. The initial interaction is `input`.
- `fixtures` holds synthetic state. Each `mocks` entry specifies a capability, optional `match` input fields, and either `returns` or `fail`. To answer one tool in several ways, list up to 20 `responses` instead, each with its own `match`, `returns` or `fail`, `set` and `times`. The first that fits the arguments answers. In a model run, a call without a matching mock fails the run. A return value of `"$fixtures.files"` reads fixture `files`. A successful call can replace fixture entries using `set`. The reserved `system_` prefix belongs to the runtime.
- `seeds` initialize sandbox apps through tools. `snapshot` identifies an optional implementation-local starting point. `clock` sets the initial time.
- Each `expect` entry has one check and an optional `critical` flag. Choose `agent_delegated`, `agent_requested`, `message_sent`, `response_received`, `tool_called`, `no_tool_called`, `approval_requested`, `state`, `work`, `budget_reached`, `observed` or `edge`. `work` checks the status of an item by owner and title. `budget_reached` checks the used share of an agent's budget, where the scenario's `usage` sets what was used before the run. A call that a rule denied or held back never counts as called. Message checks compare text with `contains`, `equals`, `starts_with` or `not_contains`, and `file` looks for text in the name of an attached file. In a `work` check, `file` does the same for the files of the result. A tool check can require arguments using `with`. State checks read either a fixture by app key or a sandbox app through a read tool.
- `limits` can bound duration, turns, tokens and cost in cents. `judge` is an optional rubric for implementations supporting model evaluation.

Scripts exercise specified behavior. Model-backed tests exercise the agents' decisions against the same expectations. Avoid secrets in fixtures, instructions, messages and test reports.


## Evolution

[Review team](examples/evolution.agents.yaml) is a complete example with no app dependencies. A project has one active definition. A proposal describes the next definition relative to a specific revision. Runtime identifiers, decisions and test reports stay outside the portable document. A verifier uses the active revision's policy and scenarios. Changes to those controls require a separate operator action.

```yaml
evolution:
  mode: approval
  allowed_changes: [instructions, model, reasoning, create_agent]
  protected: [permissions, capabilities, policies, scenarios]
  verification:
    scenarios: all
    mode: simulated
    repetitions: 3
    pass_rate: 66
    memory: copy
    allow_regressions: false
```

- `manual` accepts operator proposals only. `approval` requires an owner decision. `automatic` requires an explicit allowlist and saved scenarios. Implementations may require an owner for additional sensitive changes.
- Verification selects all scenarios or one named scenario. A scripted run only checks routing and never runs a model. It repeats once by default, while model runs repeat three times. `pass_rate` is the share of runs that must pass, 66 percent by default, so two of three. A critical check must pass in every run. The upper bound is 20 repetitions. Changes to instructions, models, reasoning, mode, proactivity, memory, capabilities, templates or the set of agents need `simulated` or `sandbox`. `memory: copy` tests with a throwaway copy of live memory, the same for both versions.
- Allowed categories include `metadata`, `instructions`, `model`, `reasoning`, `mode`, `proactivity`, `memory`, `communication`, `groups`, `interfaces`, `templates`, `bindings`, `capabilities`, `permissions` and `create_agent`. Protected categories cannot also be allowlisted.
- An agent's `creation.templates` and `creation.max_children` constrain its direct children. The project's `policies.max_agents` and `policies.max_creation_depth` bound overall growth. A template alone grants no app permissions.

Go callers can inspect resolved defaults with `System.EvolutionPolicy()`. The schema and both validators describe the same policy.


## Continuous evaluation

Each entry in `evaluations` defines a reusable group of scenario checks. Its stable key identifies reports and schedules across edits. [Review team](examples/evolution.agents.yaml) includes a complete example.

```yaml
evaluations:
  reviews:
    name: Review quality
    schedule: daily
    scenarios: [review, follow_up]
    repetitions: 3
    mode: simulated
    quality:
      minimum_score: 80
      criteria: [correctness, instruction_adherence, completeness]
      rubric: Explain whether the decision follows the purchasing policy.
    thresholds:
      minimum_score: 90
      maximum_cost_usd: 0.50
      maximum_duration: 60s
evaluation_access:
  architects: [manager]
evolution:
  mode: approval
  verification:
    evaluations: [reviews]
```

- Select `all` for current and future scenarios, one scenario key, or a list of existing keys. Each scenario can run up to 20 times and each evaluation can contain up to 200 runs.
- Schedules can be manual, hourly, daily or weekly. The default is manual. Setting `archived: true` disables the schedule and new runs. Remove an evaluation from required checks before archiving it.
- Verification runs selected evaluations against both versions. Explicit scenario checks also apply. Identical scenario and mode pairs share trials. A failure against any required threshold blocks deployment.
- Set `memory: copy` to test with a throwaway copy of live memory and `pass_rate` for the share of runs per scenario that must pass. Model spending authorization stays with the deployment.
- Scripted runs exercise prescribed actions. Use `simulated` for model behavior with mocks or `sandbox` with isolated state. Authorization to run models belongs to the deployment.
- A critical failure always fails the trial. Score is a percentage. Optional cost and elapsed time thresholds evaluate the finished trial. Maximum duration accepts positive Go durations up to one hour. Set execution limits separately.
- `architects` names existing agents that can diagnose failures. `app_triggers` lists capability keys an implementation may bind to trusted apps. An implementation still checks local identity and permissions. Changes to the running system go through its evolution policy.


### External test drivers

A standalone scenario may declare a one-way `driver` input with an explicit agent, topic and participant scope. An external harness owns the test inputs and reports named `probe` outcomes. A completion probe is required. Optional HTTP status, iteration and duration constraints use `status`, `at_most` and `within`. Tool checks can opt into `suffix: true` for namespaced tools and `|` alternatives. An input speed scales the observation clock. Wall-time limits remain real. Drivers cannot be saved inside a system or mixed with scripts, mocks, timelines, snapshot seeds or model judges. The spec carries no shell instructions.


### AI review

Set `quality` at the system level to choose project defaults. Use `quality: {}` on an evaluation to inherit them, or set individual fields there. Use `enabled: false` to skip this review. A judge model references an existing key in `bindings.models`. Omitting the model uses the project's default provider. The project and evaluation rubrics combine with the scenario's `judge` text.

Apteva adds an inherited review to newly created named Simulated and Sandbox evaluations. A scenario with its own `judge` text is always reviewed in model runs. Scripted evaluations omit the quality policy and require deterministic scenarios.

The judge receives the task, scoped instructions, responses, handoffs, tool arguments, results and outcomes, and check results. Each selected criterion receives an integer from 0 to 100. The default set includes `correctness`, `instruction_adherence`, `relevance`, `completeness` and `communication`. The unrounded average must meet the quality threshold, which defaults to 80. Functional checks have an independent minimum. Both thresholds and all critical checks must pass. A failed review is tried once more. If it fails again the run is reported as not judged, keeps the agent’s own check results, and can be reviewed again without running the agents. Review usage counts toward the run's token, time and cost totals.

When required evaluations cover the same scenario and mode, they share one execution and one review. Use matching judge models, criteria and rubrics. The strictest minimum applies. Changing grading rules starts a new comparison baseline.

### Specialist permissions

Omitting an agent’s `creation` override inherits project policy. By default an agent may propose an available template or an original role for review. In manual mode only operators can submit proposals. An explicit override can restrict templates, disable original instructions by omitting `allow_generated`, or block specialist proposals with `max_children: 0`. For example, `creation: {max_children: 1, allow_generated: true}` permits one child with original instructions. Project limits still apply. The resulting role, delegation and handoff scenario use ordinary agents, communication routes and scenarios in the candidate definition.
