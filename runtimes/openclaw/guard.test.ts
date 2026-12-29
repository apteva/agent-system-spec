import { mkdtempSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { expect, mock, test } from "bun:test"

mock.module("openclaw/plugin-sdk/plugin-entry", () => ({ definePluginEntry: (x: unknown) => x }))
const { Talk, Work, conversation, conversationOf, decide, jobs, meant, session, default: plugin } = await import("./guard/index.js")

const rules = {
  manager: { send: [], request: [], delegate: ["files"], tools: {}, open: [] },
  lead: { send: [], request: ["files"], delegate: ["files"], tools: {}, open: [] },
  files: { send: [], request: [], delegate: [], tools: { docs__read: "allow", docs__delete: "ask" }, open: [] },
}

test("an agent contacts only those on its lists", () => {
  const all = { lead: { ...rules.lead, send: ["manager"], delegate: [] } }
  const may = (tool: string, to?: string, agent = "lead") => !decide(all, agent, tool, { to, message: "Hi" })?.block
  expect([may("send_message", "manager"), may("ask", "files")]).toEqual([true, true])
  expect([may("send_message", "files"), may("ask", "manager"), may("hand_over", "files"), may("ask", "lead"), may("ask"), may("ask", "files", "stranger")]).toEqual(Array(6).fill(false))
  for (const tool of ["sessions_spawn", "sessions_send", "subagents"]) expect(may(tool, "files")).toBe(false)
  expect(decide(rules, "lead", "cancel", { work: "Prices" })).toBeUndefined()
})

test("tools follow the agent system file", () => {
  expect(decide(rules, "files", "docs__read", {})).toBeUndefined()
  expect(decide(rules, "files", "docs__delete", {}).requireApproval.allowedDecisions).toEqual(["allow-once", "deny"])
  expect(decide(rules, "files", "docs__other", {}).block).toBe(true)
})

const daily = { name: "daily", agent: "lead", title: "Report", message: "Write it.", paused: false, cron: ["0 9 * * *"], timezone: "Europe/Paris" }
test("a schedule with a title gets a session that lasts, others use the main chat", () => {
  const [a, b] = jobs([daily, { ...daily, name: "hello", title: "", paused: true }])
  expect(a).toMatchObject({ declarationKey: "agent-system:daily:0", agentId: "lead", enabled: true, sessionTarget: "session:agent-system-daily" })
  expect(a.schedule).toEqual({ kind: "cron", expr: "0 9 * * *", tz: "Europe/Paris", staggerMs: 0 })
  expect(b).toMatchObject({ enabled: false, sessionTarget: "main", name: "hello" })
})

const report = { key: "s", agent: "lead", title: "Report", schedule: "daily" }
const from = { agent: "lead", key: "s" }

test("work stays open until the results of others are back", () => {
  const work = new Work()
  const x = work.start(report)
  expect(work.busy("s")).toBe(true)
  const one = work.start({ key: "a", agent: "files", from }), two = work.start({ key: "b", agent: "files", from })
  expect(work.answered("s", "I asked my colleagues.", true)).toEqual([])
  expect(work.answered("a", "One.", true)).toEqual([one])
  expect(work.answered("b", "Two.", true)).toEqual([two])
  work.seen("s", [{ role: "user", content: `Result ${one.id}` }, { role: "assistant", content: two.id }])
  expect(work.answered("s", "One is back.", true)).toEqual([])
  expect(work.busy("s")).toBe(true)
  work.seen("s", [{ role: "user", content: [{ type: "text", text: `Result ${two.id}` }] }])
  expect(work.answered("s", "The report.", true)).toEqual([x])
  expect([x.status, work.busy("s")]).toEqual(["done", false])
})

test("a result that got lost does not stop a schedule for good", () => {
  const work = new Work()
  work.start(report)
  work.start({ key: "a", agent: "files", from })
  work.answered("s", "I asked.", true)
  work.answered("a", "One.", true, undefined, 1000)
  expect(work.busy("s", 2000)).toBe(true)
  expect(work.busy("s", 1000 + 11 * 60_000)).toBe(false)
})

test("work that breaks or misses its data has failed, and questions need none", () => {
  const schema = { type: "object", properties: { n: { type: "integer" } }, required: ["n"] }
  for (const [text, ok, s, title, status] of [
    ["Done", false, undefined, "Report", "failed"],
    ["FAILED: no data", true, undefined, "Report", "failed"],
    ["Done", true, schema, "Report", "failed"],
    ["Done", true, schema, "", "done"],
  ] as const) {
    const work = new Work()
    work.start({ ...report, title })
    expect(work.answered("s", text, ok, s)[0].status).toBe(status)
  }
})

test("cancelled work takes along what others do for it", () => {
  const work = new Work()
  const [x, y, z] = [work.start({ ...report, from }), work.start({ key: "a", agent: "files", from }), work.start({ key: "b", agent: "files", from: { agent: "files", key: "a" } })]
  work.cancel(y)
  expect([x, y, z].map((w) => w.status)).toEqual(["working", "cancelled", "cancelled"])
  expect(work.waits("s")).toBe(true) // For the first one.
})

test("the count of messages covers an hour and one agent", () => {
  const talk = new Talk()
  for (let i = 0; i < 200; i++) expect(talk.over("lead", i)).toBe(false)
  expect([talk.over("lead", 300), talk.over("desk", 300), talk.over("lead", 305 + 60 * 60_000)]).toEqual([true, false, false])
})

test("a conversation is a session of its own", () => {
  const key = session("support", "customer=42")
  expect(key).toMatch(/^agent:support:c-[0-9a-f]+$/)
  expect(conversationOf(key)).toBe("customer=42")
  expect(session("support", "")).toBe("agent:support:main")
  for (const other of ["agent:support:main", "agent:support:c-xyz", "", undefined]) expect(conversationOf(other)).toBe("")
})

test("an event says which conversation it belongs to", () => {
  expect(conversation("customer", { customer: 42 })).toBe("customer=42")
  expect(conversation("customer", { customer: " Zoë " })).toBe("customer=Zoë")
  for (const customer of [undefined, null, "", " ", 1.5, true, {}, "a\nb", "x".repeat(201)]) expect(conversation("customer", { customer })).toBeUndefined()
  expect(conversation("customer", undefined)).toBeUndefined()
})

test("an event reaches the triggers that it matches", () => {
  const events = [
    { name: "all", capability: "mail", names: ["received", "sent"] },
    { name: "invoices", capability: "mail", names: ["received"], match: { folder: "invoices" } },
  ]
  const names = (e: object) => meant(events, e).map((t: { name: string }) => t.name)
  expect(names({ capability: "mail", name: "received", payload: { folder: "invoices" } })).toEqual(["all", "invoices"])
  expect(names({ capability: "mail", name: "received", payload: { folder: "spam" } })).toEqual(["all"])
  expect(names({ capability: "mail", name: "sent" })).toEqual(["all"])
  expect(names({ capability: "chat", name: "received" })).toEqual([])
})

test("work of a group goes to the agent with the least of it", () => {
  const work = new Work()
  const drones = ["drone-1", "drone-2", "drone-3"]
  expect(work.choose("drone", drones)).toBe("drone-1")
  work.start({ key: "a", agent: "drone-2", title: "Scan" })
  expect(work.choose("drone", drones)).toBe("drone-3")
  expect(work.choose("drone", drones)).toBe("drone-1")
  // Who has a conversation keeps it, also with more work than others.
  expect(work.choose("drone", drones, "field=7")).toBe("drone-3")
  work.start({ key: "b", agent: "drone-3", title: "Scan" })
  expect(work.choose("drone", drones, "field=7")).toBe("drone-3")
  expect(work.choose("drone", drones.slice(0, 2), "field=7")).toBe("drone-1")
})

test("one answer ends all work that waited in a conversation", () => {
  const work = new Work()
  work.start({ key: "s", agent: "support", title: "Answer", schedule: "mail" })
  work.start({ key: "s", agent: "support", title: "Answer", schedule: "mail" })
  work.answered("s", "Both answered.", true)
  expect(work.all.map((x: { status: string }) => x.status)).toEqual(["done", "done"])
})

test("every agent of a group has the job of its schedule", () => {
  const all = jobs([{ ...daily, agent: "drone" }], { drone: ["drone-1", "drone-2"] })
  expect(all.map((j: { agentId: string; declarationKey: string }) => [j.agentId, j.declarationKey])).toEqual([
    ["drone-1", "agent-system:daily:0:drone-1"],
    ["drone-2", "agent-system:daily:0:drone-2"],
  ])
})

/** start runs the plugin with an OpenClaw that only notes what it is asked to do. */
function start(config: object, { refuse = 0, busy = "", dir = mkdtempSync(join(tmpdir(), "guard-")) } = {}) {
  const hooks: Record<string, Function> = {}, routes: Record<string, Function> = {}, sent: { sessionKey: string; message: string; deliveryContext?: object }[] = [], steered: string[] = [], stopped: string[] = []
  const enqueueSessionEvent = (message: string, to: Omit<(typeof sent)[0], "message">) => {
    const accepted = async () => {
      if (refuse-- > 0) return { ok: false, error: "agent unavailable during gateway startup" }
      sent.push({ ...to, message })
      return { ok: true }
    }
    return { accepted: accepted(), settled: new Promise(() => {}), cancel: () => stopped.push(to.sessionKey) }
  }
  const getSessionEntryAsync = async () => ({ deliveryContext: { channel: "telegram", to: "7" } })
  const make: Record<string, Function> = {}, commands: Record<string, Function> = {}, notices: { sessionKey: string; text: string }[] = []
  const captureSessionGeneration = async (at: object) => at
  const postSessionNotice = async (n: { generation: { sessionKey: string }; notice: { text: string } }) => notices.push({ sessionKey: n.generation.sessionKey, text: n.notice.text })
  plugin.register({
    pluginConfig: config,
    logger: { warn() {}, error() {} },
    runtime: { state: { resolveStateDir: () => dir }, system: { enqueueSessionEvent, captureSessionGeneration, postSessionNotice }, agent: { session: { getSessionEntryAsync } } },
    session: { workflow: { steerActiveRun: async (m: { sessionKey: string; text: string }) => ({ steered: m.sessionKey === busy && steered.push(m.text) > 0 }) } },
    on: (name: string, f: Function) => (hooks[name] = f),
    registerTool: (f: Function, { name }: { name: string }) => (make[name] = f),
    registerCommand: (c: { name: string; handler: Function }) => (commands[c.name] = c.handler),
    registerHttpRoute: (r: { path: string; handler: Function }) => (routes[r.path] = r.handler),
  })
  const event = async (e: unknown) => {
    const res = { statusCode: 200, end() {} }
    await routes["/agent-system-guard/event"]([JSON.stringify(e)], res)
    return res.statusCode
  }
  const state = async () => {
    let body = ""
    await routes["/agent-system-guard/state"]({}, { setHeader() {}, end: (b: string) => (body = b) })
    return JSON.parse(body)
  }
  /** use lets an agent call one of the tools. It returns nothing if the agent does not have it. */
  const use = async (key: string, name: string, params: object) => (await make[name]({ agentId: key.split(":")[1], sessionKey: key })?.execute("1", params))?.content[0].text
  /** end finishes a turn in a session with an answer. */
  const end = async (key: string, answer: string, success = true) => {
    const messages = [...sent.filter((m) => m.sessionKey === key).map((m) => ({ role: "user", content: m.message })), { role: "assistant", content: answer }]
    hooks.agent_end({ messages, success }, { agentId: key.split(":")[1], sessionKey: key })
    await Bun.sleep(1)
  }
  return { hooks, sent, steered, stopped, event, state, use, end, dir, commands, notices }
}
const all = (...names: string[]) => Object.fromEntries(names.map((n) => [n, { send: names, request: names, delegate: names, tools: {}, open: [] }]))
const lead = "agent:lead:main"
const mail = { name: "mail", agent: "support", capability: "mail", names: ["received"], conversation: "customer", message: "Answer it.", title: "Answer" }

test("an event waits until OpenClaw takes work", async () => {
  const claw = start({ agents: {}, events: [mail] }, { refuse: 1 })
  expect(await claw.event({ capability: "mail", name: "received", payload: { customer: 42 } })).toBe(202)
  expect(claw.sent).toEqual([])
  await Bun.sleep(700)
  expect(claw.sent).toMatchObject([{ sessionKey: session("support", "customer=42") }])
  expect(claw.sent[0].message).toStartWith("Answer it.")
})

test("nobody gets an event without its conversation, and the owner learns why", async () => {
  const claw = start({ agents: {}, events: [mail] })
  expect(await claw.event({ capability: "mail", name: "received", payload: {} })).toBe(202)
  expect(await claw.event({ capability: "mail" })).toBe(400)
  expect(claw.sent).toEqual([])
  const { said, work } = await claw.state()
  expect(said[0].text).toContain("does not say which customer")
  expect(claw.notices[0].sessionKey).toBe("agent:support:main")
  expect(work).toEqual([])
})

test("a message to a group reaches all others and stays in its conversation", async () => {
  const drones = ["drone-1", "drone-2", "drone-3"]
  const claw = start({ agents: all("drone", ...drones), groups: { drone: drones } })
  const key = session("drone-1", "field=7")
  expect(await claw.use(key, "send_message", { to: "drone", message: "Rain" })).toBe("Sent.")
  expect(claw.sent.map((m) => m.sessionKey)).toEqual(["drone-2", "drone-3"].map((d) => session(d, "field=7")))
  expect(claw.sent[0].message).toEndWith("\nRain")
  expect(await claw.use(key, "ask", { to: "drone", message: "Look" })).toStartWith("drone-2 has it")
  // What the other one sends for it stays in the conversation too.
  await claw.use(claw.sent[2].sessionKey, "send_message", { to: "drone-3", message: "Look too" })
  expect(claw.sent[3].sessionKey).toBe(session("drone-3", "field=7"))
})

test("work comes back to the session that gave it away, with its own work still open", async () => {
  const claw = start({ agents: all("lead", "builder", "painter") })
  await claw.use(lead, "hand_over", { to: "builder", title: "Chair", message: "Build a red chair." })
  const builder = claw.sent[0].sessionKey
  await claw.use(builder, "hand_over", { to: "painter", title: "Paint", message: "Paint it red." })
  const painter = claw.sent[1].sessionKey
  await claw.end(builder, "The painter works on it.")
  expect(claw.sent.length).toBe(2) // Not the result yet.
  await claw.end(painter, "It is red.")
  expect(claw.sent[2]).toMatchObject({ sessionKey: builder, message: expect.stringContaining("It is red.") })
  await claw.end(builder, "A red chair.")
  expect(claw.sent[3]).toMatchObject({ sessionKey: lead, message: expect.stringContaining("A red chair.") })
  await claw.end(lead, "Your chair is ready.")
  const { said, work } = await claw.state()
  expect(said).toMatchObject([{ agent: "lead", text: "Your chair is ready." }])
  expect(work.map((x: { title: string; status: string }) => [x.title, x.status])).toEqual([["Chair", "done"], ["Paint", "done"]])
})

test("very many messages wait until the owner agrees", async () => {
  const claw = start({ agents: all("lead", "desk") })
  const send = (message: string) => claw.use(lead, "send_message", { to: "desk", message })
  for (let i = 0; i < 200; i++) expect(await send("Hi")).toBe("Sent.")
  for (const text of ["One more", "Two more"]) expect(await send(text)).toContain("waits until the owner agrees")
  expect(claw.sent.length).toBe(200)
  expect(claw.notices).toMatchObject([{ sessionKey: lead, text: expect.stringContaining("/allow-messages lead") }])
  expect((await claw.commands["allow-messages"]({ args: "desk" })).text).toBe("Nothing waits from desk.")
  await claw.commands["allow-messages"]({ args: " lead " })
  expect(claw.sent.slice(200).map((m) => m.message.split("\n")[1])).toEqual(["One more", "Two more"])
  expect(await send("Hi")).toBe("Sent.")
})

test("work can be taken back, but only by who gave it away", async () => {
  const claw = start({ agents: all("lead", "builder") })
  await claw.use(lead, "hand_over", { to: "builder", title: "Chair", message: "Build." })
  expect(await claw.use("agent:builder:main", "cancel", { work: "Chair" })).toStartWith("You have no open work")
  expect(await claw.use(lead, "cancel", { work: "Chair" })).toBe("Cancelled.")
  expect(claw.stopped).toEqual([claw.sent[0].sessionKey])
  await claw.end(claw.sent[0].sessionKey, "The chair stands.")
  expect(claw.sent.length).toBe(1)
  expect((await claw.state()).work[0].status).toBe("cancelled")
})

test("open work and results outlast a restart", async () => {
  const one = start({ agents: all("lead", "builder", "painter") })
  for (const to of ["builder", "painter"]) await one.use(lead, "hand_over", { to, title: to, message: "Go." })
  one.sent.push = () => {
    throw new Error("OpenClaw stops")
  }
  await one.end(one.sent[1].sessionKey, "Painted.")
  one.hooks.gateway_stop()
  await one.end(one.sent[0].sessionKey, "", false) // Broken off, which is no result.
  const two = start({ agents: all("lead", "builder", "painter") }, { dir: one.dir })
  two.hooks.gateway_start()
  await Bun.sleep(1)
  expect(two.sent.map((m) => m.sessionKey)).toEqual([one.sent[0].sessionKey, lead])
  expect(two.sent[1].message).toContain("Painted.")
})

test("an agent has only the tools that it may use", async () => {
  const claw = start({ agents: { ...all("lead", "desk"), visitor: rules.files } })
  for (const name of ["send_message", "ask", "hand_over", "cancel"]) expect(await claw.use("agent:visitor:main", name, { to: "lead", message: "Hi", title: "Hi", work: "Hi" })).toBeUndefined()
})

test("an urgent schedule reaches the main chat as a message", async () => {
  const fire = { name: "fire", agent: "robot", title: "", message: "Smoke!", urgent: true, cron: ["0 3 * * *"] }
  expect(jobs([fire])[0].sessionTarget).toBe("session:agent-system-fire")
  const ring = async (claw: ReturnType<typeof start>) => {
    expect(claw.hooks.before_agent_reply({}, { sessionKey: "agent:robot:agent-system-fire", jobId: "j" }).handled).toBe(true)
    await Bun.sleep(1)
    return claw
  }
  const idle = await ring(start({ agents: {}, schedules: [fire] }))
  expect(idle.sent).toMatchObject([{ sessionKey: "agent:robot:main", message: "Smoke!" }])
  const busy = await ring(start({ agents: {}, schedules: [fire] }, { busy: "agent:robot:main" }))
  expect([busy.sent, busy.steered]).toEqual([[], ["Smoke!"]])
})

test("an urgent message reaches an agent that works for another one", async () => {
  const dir = mkdtempSync(join(tmpdir(), "guard-"))
  const first = start({ agents: all("lead", "robot") }, { dir })
  await first.use(lead, "hand_over", { to: "robot", title: "Clean", message: "Clean." })
  const claw = start({ agents: all("lead", "robot") }, { dir, busy: first.sent[0].sessionKey })
  await claw.use(lead, "send_message", { to: "robot", message: "Smoke!", urgent: true })
  await claw.use(lead, "send_message", { to: "robot", message: "Good work." })
  expect(claw.steered).toEqual([expect.stringContaining("Smoke!")])
  expect(claw.sent).toMatchObject([{ sessionKey: "agent:robot:main" }])
  // In another conversation, the agent does something else.
  await claw.use(session("lead", "room=2"), "send_message", { to: "robot", message: "Smoke!", urgent: true })
  expect(claw.sent[1].sessionKey).toBe(session("robot", "room=2"))
})

test("the sender learns that a message did not arrive", async () => {
  const claw = start({ agents: all("lead", "robot") })
  claw.sent.push = () => {
    throw new Error("gone")
  }
  expect(await claw.use(lead, "send_message", { to: "robot", message: "Hi" })).toBe("Not delivered to robot.")
  expect(await claw.use(lead, "hand_over", { to: "robot", title: "Clean", message: "Hi" })).toBe("Not delivered to robot.")
  expect((await claw.state()).work[0].status).toBe("failed")
})

test("the owner gets the answer to an event", async () => {
  const claw = start({ agents: {}, events: [{ ...mail, conversation: undefined }] })
  await claw.event({ capability: "mail", name: "received" })
  await Bun.sleep(1)
  const [{ sessionKey, deliveryContext }] = claw.sent
  expect(deliveryContext).toEqual({ channel: "telegram", to: "7" })
  claw.hooks.agent_end({ messages: [{ role: "assistant", content: "A fire!" }], success: true }, { agentId: "support", sessionKey })
  expect(await claw.state()).toMatchObject({ said: [{ agent: "support", text: "A fire!" }], work: [{ status: "done" }] })
})
