# Open Agent System Specification

Agent System Spec for short. Version `agent-system-spec/v1alpha1`.

An **agent system file** describes agents that work together over time: who they are, whom they may contact, what they may use and what starts them. The same file runs on any runtime that supports what it uses.

MUST, SHOULD and MAY have the meaning of [RFC 2119](https://www.rfc-editor.org/rfc/rfc2119).

## 1. Documents

| Kind | What it holds | Who writes it |
|---|---|---|
| `System` | Agents and how they work together. The same everywhere. | The author |
| `Local` | Models, connections and parameter values of one installation. | The person who installs it |
| `Quality` | Test situations, evaluations and how the system may change. Agents never see it. | The author |
| `Runtime` | What one runtime supports. | The runtime |

A document is one YAML 1.2 or JSON document of up to 2 MiB. A reader MUST reject unknown fields, repeated keys, aliases, anchors, tags and values of the wrong type. Names have 1 to 64 lowercase letters, digits, `-` and `_`, and start with a letter.

No document holds secrets. A `Local` file names the environment variables that do.

## 2. System

Only `apiVersion`, `kind`, `name` and `agents` are required. This is a complete system:

```yaml
apiVersion: agent-system-spec/v1alpha1
kind: System
name: Assistant
agents:
  assistant:
    instructions: Answer questions about the project.
```

**Core**

- `agents`: each has `instructions` or a `template`. Optional: `name`, `description` (for other agents), `model`, `effort` and `skills`.
- `communication` lists whom an agent may `send` to, `request` an answer from or `delegate` work to. Each entry is an address, see below.
- `capabilities` name what the system needs from outside, with its tools. An agent gets a capability by listing it.
- `entry` is the agent that people talk to by default.

**Optional parts**

- `permissions` on an agent: `default` and lists for `allow`, `ask` and `deny`, per capability.
- `result` on an agent: a schema for the data of its finished work.
- `triggers`: a `schedule` or an `event`, with the message to send. With a `title`, each run is a work item. A schedule either runs `once` at a whole-second RFC 3339 instant with a zone or repeats `every` hour, day, week, month or number of minutes that divides an hour, such as `15m`.
- `conversation`, `urgent` and `expires` on a trigger: the properties of its message, see below.
- `people`: others than the owner whom agents can write to.
- `count` on an agent: the entry is a **group** with this many agents at the start.
- `budget` on an agent or the system: `cost_usd`, `tokens` or both, per `day` or `month` in UTC.
- `templates`: behavior that several agents share. A template never grants access. Values of the agent win.
- `creation` on an agent, with `limits` for the system: the groups to which it may add `agents`, and how many (`max`). `any_instructions` also allows agents with a new role.
- `skills`: folders in the [Agent Skills](https://agentskills.io) format, next to the agent system file or at an HTTPS address.
- `parameters`: values that differ per installation. Text refers to them as `{{name}}`. Write `\{{` for plain text. A value is filled in once and is never read as a placeholder. Do not use parameters for secrets.
- `id`, `version` ([SemVer](https://semver.org)), `description`, `authors` and `license` identify a published system.

**Addresses.** These are all that an agent can write to:

| Address | Who |
|---|---|
| `lead` | An agent |
| `drone` | A group: an entry with a `count` |
| `drone-7` | One agent of a group |
| `@owner` | The owner. Always there, and every agent may write to them. |
| `@operator` | A person under `people` |

**People.** `approver` under `permissions` names the person who decides the calls that ask. Without it, the owner does. The `Local` file says who a person is. **Without an entry there, it is the owner**, so a system with several roles also works for one person. Budgets and changes to the system stay with the owner. Customers are no people in this sense: they are conversations.

**Groups.** `count: 4` on `drone` makes the agents `drone-1` to `drone-4`. They share their instructions and rights, and nothing else. `count: 0` starts with none. The `Local` file can change the number under `counts`. In a connection there, `{{member}}` stands for the number of each agent, or for the name of an agent that was added: `http://drone-{{member}}.local/mcp`.

**Messages.** Whatever reaches an agent is a message, from an agent, a person, a schedule or an event. All of them can have these properties:

| Property | Meaning | Without it |
|---|---|---|
| `conversation` | What it belongs to: a name and a value, such as `customer=42` | The main conversation of the agent |
| `urgent` | Goes ahead of the messages that wait | It waits its turn |
| `expires` | How long it is of use, such as `90s`, `2h` or `3d` | It stays |

`conversation` on an event trigger names the field of the event that holds the value: text or a whole number.

**Tool contracts.** A capability lists each tool with `description`, `input`, `output` and `read_only`. An agent gets exactly the listed tools, whatever else the connected server offers. Without `input`, the connected server decides what a tool takes. List it for tools that matter, so that an agent knows it on every runtime. A capability without `tools` gives access to everything that is connected, and nothing can be checked beforehand.

**Schemas** use this part of JSON Schema: `type`, `description`, `enum`, `properties`, `required`, `additionalProperties` (true or false), `items`, `minItems`, `maxItems`, `minLength`, `maxLength`, `minimum`, `maximum`. Each schema has exactly one `type`.

**Extensions** hold settings of one runtime under its reverse domain name, such as `ai.apteva`. A tool that reads and writes documents MUST keep extensions that it does not know. A runtime MAY ignore them, unless `required_extensions` lists the name. Then it MUST refuse the system if it does not understand the extension.

## 3. Behavior

A runtime that claims a feature as `exact` MUST follow its rules.

### Messages

- **MSG-1** An agent can contact only the agents on its `send`, `request` and `delegate` lists. A refused message reaches nobody, and the sender is told. Every agent may `send` and `request` to `@owner`.
- **MSG-2** An answer needs no permission. Only the agent that received a request or delegation can answer it.
- **MSG-3** A message to a stopped agent waits and is delivered once the agent runs again.
- **MSG-4** An answer counts as soon as it is written. If the requester is stopped, it gets the answer once it runs again. An answer is never dropped for being late.
- **MSG-5** A runtime may deliver a message again after a crash, but an agent MUST NOT act on the same message twice. Within a conversation, messages between the same two agents arrive in order.
- **MSG-6** If a message can never be delivered, for example because the agent was removed, the sender is told.
- **MSG-7** Agents that keep sending each other messages MUST be stopped at some point, and the owner is asked whether to go on.
- **MSG-8** An urgent message goes ahead of all that wait. An agent that works gets it after its current tool call at the latest, and an agent that waits for a decision gets it at once. Afterwards it goes on with its earlier work. What an agent sends because of it is urgent too. Everybody may send one. It gives no other right: contact rules, approvals and budgets still apply.
- **MSG-9** A message that was not delivered before it expired is dropped. If an agent or a person sent it, they are told. Its work item is `cancelled`. An answer never expires.

### Conversations

- **CONV-1** An agent keeps a separate history for each conversation. It never sees the messages of one in another. This separates histories, not tools: a tool that reads all orders still reads all orders.
- **CONV-2** Whatever an agent sends, asks, hands over or answers stays in the conversation that it works in. The runtime takes care of that, and agents never handle an identifier. The answer or decision of a person returns to the conversation of the question, and an approval counts only there. A conversation that waits does not hold up another one.
- **CONV-3** The value comes from the event or from the chat, never from an agent. The same name and value is the same conversation, whichever trigger it came through. An event without the value is not used, and the owner is told.

The main conversation of an agent has no name. Work that starts there reaches other agents in their main conversation.

### Work

- **WORK-1** A delegation creates one work item that belongs to its recipient. Its status is `open`, `working`, `waiting`, `done`, `failed` or `cancelled`. The answer closes it.
- **WORK-2** Failed work is reported as failed, never as done.
- **WORK-3** If the agent has a `result` schema, finished work carries data that fits it. Other data is refused, the agent is told why, and the requester does not see it.
- **WORK-4** Whoever delegated work can cancel it. Work that is cancelled before its delivery is never delivered.

### Tools

- **TOOL-1** An agent can use only the listed tools of its own capabilities. Names that the local file changes work the same.
- **TOOL-2** `deny` wins over `ask`, and `ask` wins over `allow`. A denied call never runs. Without permissions, all listed tools are allowed.
- **TOOL-3** `ask` holds one exact call until the owner decides. After approval it runs once with the same input. As a `default`, `ask` lets `read_only` tools through.
- **TOOL-4** A refused call never runs. A call without a decision keeps waiting or is refused. It never runs.
- **TOOL-5** The error of a tool reaches the agent. The runtime does not repeat the call by itself unless the tool is `read_only`.

### Owner

- **OWN-1** A question to `@owner` stays open until it is answered. The answer reaches the agent that asked.
- **OWN-2** No agent can answer or approve as the owner.

### People

- **PEOPLE-1** An agent can contact only the people on its lists. A question or a held call reaches the person that it is meant for.
- **PEOPLE-2** A person can answer and decide only what they were asked. The owner can answer and decide everything. No agent can do it for a person.

### Groups

- **GROUP-1** Each agent of a group has its own history, work, budget and connections, and knows its name.
- **GROUP-2** A `send` to a group reaches all others in it. A `request` or `delegate` goes to one of them: the one that runs and has the least open work. Within a named conversation, it is always the same one.
- **GROUP-3** A trigger with a `title` goes to one agent of the group, and one without reaches all. An event from the connection of one agent goes to this one.

### New agents

- **NEW-1** An agent can add agents to the groups under `creation`, up to `max` at the same time and within `limits`. It chooses the name and may add a text about it, such as "Client: Acme". Everything else comes from the group.
- **NEW-2** With `any_instructions`, it can also add an agent with a new role. That one gets no capability that its creator does not have, with the same permissions. It can contact only its creator, and it spends the budget of its creator.
- **NEW-3** An agent can remove only agents that it added.

### Triggers

- **TRIG-ONCE** A one-time trigger has only `once` in its schedule. A titled one-time trigger may set a separate `due` on the trigger after its start. Manual execution consumes the same occurrence. Restarts and retries must preserve the identity of the work and must not start another run.
- **TRIG-1** A schedule sends its message at its local time, also across clock changes. A day that a month does not have means its last day.
- **TRIG-2** A time is skipped while the message of an earlier time still waits. With a `title`, it is also skipped while the earlier work item is open.
- **TRIG-3** Times that passed while the runtime was off count once.
- **TRIG-4** An event trigger reacts only to the listed names and `match` values.

### Budgets

- **BUD-1** Once a budget is used up, new work waits and the owner is asked. A running call is not interrupted.
- **BUD-2** If a runtime cannot measure the cost of a model, it MUST NOT treat it as zero for `cost_usd`.

### Changes

- **CHG-1** The `Quality` file of the running system decides about its successor. A change to the `Quality` file itself always needs the owner.

`changes` in the `Quality` file says what agents may propose. With the mode `manual`, that is nothing: only the owner changes the system. With `approval`, the owner decides about each proposal. With `automatic`, a proposal takes effect once the evaluations under `require` have passed. Only the owner changes parts under `protected`, and parts that are missing from `allowed` if that is set. Without `changes`, the mode is `approval`.

Not tested yet: CHG-1 on a runtime. The function `Review` of the Go package follows it.

The case for the unknown cost of a model has not run on any runtime yet, because no adapter claims `budget_cost`.

## 4. Runtime support

A `Runtime` document gives each feature a level: `exact`, `approximate` with a note, or `none`. A feature that is missing counts as `none`.

| Feature | Meaning |
|---|---|
| `send`, `request`, `delegate` | The three kinds of messages |
| `contact_rules` | MSG-1, also for refused messages |
| `offline_delivery` | MSG-3 and MSG-4 |
| `owner_messages` | Agents can tell and ask the owner |
| `loop_limit` | MSG-7 |
| `tools`, `tool_deny`, `tool_ask` | TOOL-1, TOOL-2, TOOL-3 and TOOL-4 |
| `work_status`, `results` | WORK-1 and WORK-2, WORK-3 |
| `schedules`, `events` | Triggers |
| `budget_tokens`, `budget_cost` | Budgets |
| `models`, `effort`, `skills` | The fields with these names |
| `conversations`, `urgent`, `expires` | CONV-1 to CONV-3, MSG-8, MSG-9 |
| `people` | PEOPLE-1 and PEOPLE-2 |
| `count`, `creation` | GROUP-1 to GROUP-3, NEW-1 to NEW-3 |

Before it deploys a system, a runtime MUST compare what the system uses with what it supports:

1. A feature with `none` stops the deployment.
2. A **safeguard** with `approximate` stops it too, unless the `Local` file lists the feature under `accept`. Safeguards are `contact_rules`, `tool_deny`, `tool_ask`, `budget_tokens`, `budget_cost`, `loop_limit`, `conversations` and `people`.
3. Any other difference is shown to the person who installs the system.

## 5. Tests

A scenario in a `Quality` file has `steps` that happen to the system, `tools` that give made-up answers and `expect`, what must be true. With a `script`, fixed decisions replace the model, so the runtime itself is tested. Without it, the agents decide.

The files in [conformance/cases](conformance/cases) are such scenarios. The test kit plays the model and the tools, so it records what an agent really saw and called. Steps can also stop an agent, remove it, restart the whole runtime or let it miss the time of a schedule. `as` says which person does a step, and `refused` that the runtime must not let them. `together` and `not_together` check what an agent had in front of it at the same time, and so whether histories are apart.

A scenario of a system can run both ways: `agent-system test -model` ignores its script. Its `expect` should then not depend on how a model words something. Check calls, work and data. To prove that a result came back, let a tool return a number that nobody else can know, and expect it in the answer. An answer with `from` returns what an agent wrote with another tool before.

| Result | Meaning |
|---|---|
| `passed`, `failed` | The runtime follows the rule, or it does not although it claims to |
| `differs` | The runtime does something else, and its `Runtime` document says so |
| `unsupported` | The runtime does not offer the feature |

A runtime may claim `exact` only if the cases for that feature pass. Section 3 lists the rules without a case.

## 6. Versions

- While the version contains `alpha`, anything may change. Each change is listed in the release notes.
- `v1` stays readable: later `v1` readers accept every earlier `v1` document. New optional fields may be added.
- A field is removed only in a new major version, at least one year after it was marked as deprecated.
- A reader refuses a version that it does not know. It never guesses.
