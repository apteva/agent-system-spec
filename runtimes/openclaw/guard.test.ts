import { expect, mock, test } from "bun:test"

mock.module("openclaw/plugin-sdk/plugin-entry", () => ({ definePluginEntry: (x: unknown) => x }))
const { Talk, Work, decide, jobs } = await import("./guard/index.js")

const rules = {
  manager: { send: [], request: [], delegate: ["files"], tools: {}, open: [] },
  lead: { send: [], request: ["files"], delegate: ["files"], tools: {}, open: [] },
  files: { send: [], request: [], delegate: [], tools: { docs__read: "allow", docs__delete: "ask" }, open: [] },
}

test("work from an agent that may only delegate gets a title", () => {
  expect(decide(rules, "manager", "sessions_spawn", { agentId: "files", task: "Update prices.md.\nKeep the rest." })).toEqual({
    params: { agentId: "files", task: "Update prices.md.\nKeep the rest.", label: "Update prices.md." },
  })
  expect(decide(rules, "manager", "sessions_spawn", { agentId: "files", task: "" }).params.label).toBe("Work")
  expect(decide(rules, "manager", "sessions_spawn", { agentId: "files", task: "Update", label: "Prices" })).toBeUndefined()
})

test("a title never widens whom an agent can contact", () => {
  expect(decide(rules, "lead", "sessions_spawn", { agentId: "files", task: "Which files?" })).toBeUndefined()
  for (const params of [{ agentId: "lead", task: "Hi" }, { task: "Hi" }, { agentId: "lead", task: "Hi", label: "Hi" }])
    expect(decide(rules, "manager", "sessions_spawn", params).block).toBe(true)
  expect(decide(rules, "files", "sessions_spawn", { agentId: "manager", task: "Hi" }).block).toBe(true)
  expect(decide(rules, "stranger", "sessions_spawn", { agentId: "files", task: "Hi" }).block).toBe(true)
})

test("tools follow the agent system file", () => {
  expect(decide(rules, "files", "docs__read", {})).toBeUndefined()
  expect(decide(rules, "files", "docs__delete", {}).requireApproval.allowedDecisions).toEqual(["allow-once", "deny"])
  expect(decide(rules, "files", "docs__other", {}).block).toBe(true)
})

const daily = { name: "daily", agent: "lead", title: "Report", message: "Write it.", paused: false, cron: ["0 9 * * *"], timezone: "Europe/Paris" }
const result = (child: string) => [{ role: "user", provenance: { kind: "inter_session", sourceSessionKey: child } }]

test("a schedule with a title gets a session that lasts, others use the main chat", () => {
  const [a, b] = jobs([daily, { ...daily, name: "hello", title: "", paused: true }])
  expect(a).toMatchObject({ declarationKey: "agent-system:daily:0", agentId: "lead", enabled: true, sessionTarget: "session:agent-system-daily" })
  expect(a.schedule).toEqual({ kind: "cron", expr: "0 9 * * *", tz: "Europe/Paris", staggerMs: 0 })
  expect(b).toMatchObject({ enabled: false, sessionTarget: "main", name: "hello" })
})

test("scheduled work stays open until the results of others are back", () => {
  const work = new Work()
  work.start("s", "lead", "Report", "daily")
  expect(work.busy("s")).toBe(true)
  work.spawned("one", "s")
  work.spawned("two", "s")
  work.answered("s", "I asked my colleagues.", true)
  expect(work.all[0].status).toBe("working")
  expect(work.busy("s")).toBe(true)
  work.seen(result("one"))
  work.answered("s", "One is back.", true)
  expect(work.all[0].status).toBe("working")
  work.seen([{ role: "user", __openclaw: { subagentCompletions: [{ sessionKey: "two" }] } }])
  work.answered("s", "The report.", true)
  expect(work.all[0].status).toBe("done")
  expect(work.busy("s")).toBe(false)
  work.start("s", "lead", "Report", "daily")
  expect(work.all.length).toBe(2)
})

test("a result that got lost does not stop a schedule for good", () => {
  const work = new Work()
  work.start("s", "lead", "Report", "daily")
  work.spawned("one", "s")
  work.answered("s", "I asked.", true)
  work.ended("one", 1000)
  expect(work.busy("s", 2000)).toBe(true)
  expect(work.busy("s", 1000 + 11 * 60_000)).toBe(false)
})

test("scheduled work that breaks or misses its data has failed", () => {
  const schema = { type: "object", properties: { n: { type: "integer" } }, required: ["n"] }
  for (const [text, ok, s] of [["Done", false, undefined], ["FAILED: no data", true, undefined], ["Done", true, schema]] as const) {
    const work = new Work()
    work.start("s", "lead", "Report", "daily")
    work.answered("s", text, ok, s)
    expect(work.all[0].status).toBe("failed")
  }
})

test("the owner decides after very many messages", () => {
  const talk = new Talk()
  const send = (now: number, agent = "lead", tool = "sessions_send") => talk.ask(agent, tool, { message: "Hi" }, now)
  for (let i = 0; i < 200; i++) expect(send(i)).toBeUndefined()
  expect(send(300, "desk")).toBeUndefined()
  expect(send(300, "lead", "docs__read")).toBeUndefined()
  send(300)!.onResolution("deny")
  expect(send(301)!.title).toBe("lead sent 200 messages in an hour")
  send(302)!.onResolution("allow-once")
  expect(send(303)).toBeUndefined()
  for (let i = 0; i < 199; i++) send(304)
  expect(send(305)).toBeDefined()
  expect(send(305 + 60 * 60_000)).toBeUndefined()
})

test("an agent can only list and cancel its helpers", () => {
  expect(decide(rules, "lead", "subagents", { action: "cancel", runId: "r" })).toBeUndefined()
  expect(decide(rules, "lead", "subagents", { action: "steer" }).block).toBe(true)
})
