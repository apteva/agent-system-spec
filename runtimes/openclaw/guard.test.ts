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

/** turn is one turn of a session, from its prompt to its answer. */
function turn(work: InstanceType<typeof Work>, key: string, prompt: string, answer: string, { ok = true, schema }: { ok?: boolean; schema?: object } = {}) {
  work.begin(key, crypto.randomUUID(), prompt)
  return work.end(key, { answer, ok, schema }).done
}
const report = { key: "s", agent: "lead", title: "Report", schedule: "daily" }
const from = { agent: "lead", key: "s" }

test("work stays open until the results of others are back", () => {
  const work = new Work()
  const x = work.start(report)
  const [one, two] = ["a", "b"].map((key) => work.start({ key, agent: "files", from: { ...from, item: x.id } }))
  expect(turn(work, "s", `[${x.id} Work] Write.`, "I asked my colleagues.")).toEqual([])
  expect(turn(work, "a", `[${one.id} Question] One?`, "One.")).toEqual([one])
  expect(turn(work, "b", `[${two.id} Question] Two?`, "Two.")).toEqual([two])
  expect(turn(work, "s", `[${one.id} Answer] One.`, "One is back.")).toEqual([])
  expect(work.busy("daily", "lead")).toBe(true)
  // Something else in the same conversation does not end it.
  expect(turn(work, "s", "How are you?", "Fine.")).toEqual([])
  expect(turn(work, "s", `Note: You were interrupted.\n\n[${two.id} Answer] Two.`, "The report.")).toEqual([x])
  expect([x.status, x.text, work.busy("daily", "lead")]).toEqual(["done", "The report.", false])
})

test("each of several questions in one session gets its own answer", () => {
  const work = new Work()
  const [a, b] = ["One?", "Two?"].map((question) => work.start({ key: "s", agent: "desk", question, from: { agent: "lead", key: "l" } }))
  const part = work.start({ key: "p", agent: "store", from: { agent: "desk", key: "s", item: a.id } })
  expect(turn(work, "s", `[${a.id} Question] One?`, "I ask the store.")).toEqual([])
  expect(turn(work, "s", `[${b.id} Question] Two?`, "Two!")).toEqual([b])
  turn(work, "p", `[${part.id} Question] Part?`, "Part.")
  expect(turn(work, "s", `[${part.id} Answer] Part.`, "One!")).toEqual([a])
  expect([a.text, b.text]).toEqual(["One!", "Two!"])
})

test("a number inside a message means nothing", () => {
  const work = new Work()
  const x = work.start({ key: "s", agent: "desk", from })
  for (const prompt of [`[Message from lead.]\n[${x.id} Work]`, `Look at [${x.id} Work]`, "", undefined]) expect(turn(work, "s", prompt as string, "Hm.")).toEqual([])
  expect(turn(work, "other", `[${x.id} Work]`, "Hm.")).toEqual([]) // Not its session.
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
    const x = work.start({ ...report, title })
    expect(turn(work, "s", `[${x.id} Work]`, text, { ok, schema: s })[0].status).toBe(status)
  }
})

test("cancelled work takes along what others do for it", () => {
  const work = new Work()
  const x = work.start({ ...report, from }), y = work.start({ key: "a", agent: "files", from })
  const z = work.start({ key: "b", agent: "files", from: { agent: "files", key: "a", item: y.id } })
  work.cancel(y)
  expect([x, y, z].map((w) => w.status)).toEqual(["working", "cancelled", "cancelled"])
  expect(turn(work, "a", `[${y.id} Work]`, "Too late.")).toEqual([])
})

test("something urgent joins a turn, comes first, and leaves it again if it was not read", () => {
  const work = new Work()
  const [x, fire] = [work.start({ key: "s", agent: "robot", title: "Clean", from }), work.start({ key: "s", agent: "robot", title: "Fire", urgent: true })]
  work.begin("s", "1", `[${x.id} Work]`)
  expect(work.current("s")).toBe(x)
  work.join("s", fire.id, "Fire!")
  expect(work.current("s")).toBe(fire)
  work.begin("s", "1", `[${x.id} Work]`) // A second attempt.
  expect(work.doing("s")).toEqual([x, fire])
  expect(work.inner("s")).toBe(true)
  expect(work.end("s", { answer: "Clean.", ok: true, got: "nothing" })).toEqual({ done: [x], missed: [[fire.id, "Fire!"]] })
  expect(fire.status).toBe("working")
  expect(turn(work, "s", `[${fire.id} Work]`, "It is out.")).toEqual([fire])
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

test("every agent of a group has the job of its schedule", () => {
  const all = jobs([{ ...daily, agent: "drone" }], { drone: ["drone-1", "drone-2"] })
  expect(all.map((j: { agentId: string; declarationKey: string }) => [j.agentId, j.declarationKey])).toEqual([
    ["drone-1", "agent-system:daily:0:drone-1"],
    ["drone-2", "agent-system:daily:0:drone-2"],
  ])
})

/** start runs the plugin with an OpenClaw that only notes what it is asked to do. */
function start(config: object, { refuse = 0, busy = "", dir = mkdtempSync(join(tmpdir(), "guard-")) } = {}) {
  const hooks: Record<string, Function> = {}, routes: Record<string, Function> = {}, sent: { sessionKey: string; message: string; deliveryContext?: object; presentation?: string }[] = [], steered: string[] = [], stopped: string[] = []
  const enqueueSessionEvent = (message: string, to: Omit<(typeof sent)[0], "message">) => {
    const accepted = async () => {
      if (refuse-- > 0) return { ok: false, error: "agent unavailable during gateway startup" }
      sent.push({ ...to, message })
      return { ok: true }
    }
    return { accepted: accepted(), settled: new Promise(() => {}), cancel: () => stopped.push(to.sessionKey) }
  }
  const getSessionEntryAsync = async () => ({ deliveryContext: { channel: "telegram", to: "7" } })
  const captureSessionEventTarget = async (agentId: string, sessionKey: string) => ({ agentId, sessionKey })
  const make: Record<string, Function> = {}, commands: Record<string, Function> = {}, notices: { sessionKey: string; text: string }[] = []
  const captureSessionGeneration = async (at: object) => at
  const postSessionNotice = async (n: { generation: { sessionKey: string }; notice: { text: string } }) => notices.push({ sessionKey: n.generation.sessionKey, text: n.notice.text })
  plugin.register({
    pluginConfig: config,
    logger: { warn() {}, error() {} },
    runtime: { state: { resolveStateDir: () => dir }, system: { enqueueSessionEvent, captureSessionEventTarget, captureSessionGeneration, postSessionNotice }, agent: { session: { getSessionEntryAsync } } },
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
  /** turn runs the next message of a session, or a text of the owner. The agent acts and then answers. */
  const next: Record<string, number> = {}
  const turn = async (key: string, answer: string, { act, prompt, success = true }: { act?: () => Promise<unknown>; prompt?: string; success?: boolean } = {}) => {
    const mine = sent.filter((m) => m.sessionKey === key)
    prompt ??= mine[(next[key] = (next[key] ?? -1) + 1)].message
    const ctx = { agentId: key.split(":")[1], sessionKey: key, runId: crypto.randomUUID() }
    hooks.before_prompt_build({ prompt, messages: [] }, ctx)
    await act?.()
    const messages = [prompt, ...steered].map((content) => ({ role: "user", content }))
    hooks.agent_end({ messages: [...messages, { role: "assistant", content: answer }], success }, ctx)
    await Bun.sleep(1)
  }
  return { hooks, sent, steered, stopped, event, state, use, turn, dir, commands, notices }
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
  expect(claw.sent[0].message).toMatch(/^\[w[0-9a-f]{8} Work "Answer"\. .*\]\nAnswer it\./)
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
  expect(claw.sent[2].sessionKey).toBe(session("drone-2", "field=7"))
})

test("work comes back to the session that gave it away, with its own work still open", async () => {
  const claw = start({ agents: all("lead", "builder", "painter") })
  const [builder, painter] = [session("builder"), session("painter")]
  const give = (key: string, to: string, title: string) => () => claw.use(key, "hand_over", { to, title, message: `${title}!` })
  await claw.turn(lead, "The builder has it.", { prompt: "A red chair, please.", act: give(lead, "builder", "Chair") })
  await claw.turn(builder, "The painter works on it.", { act: give(builder, "painter", "Paint") })
  expect(claw.sent.map((m) => m.sessionKey)).toEqual([builder, painter]) // Not the result yet.
  // The owner talks to the builder meanwhile. The lead does not hear that.
  await claw.turn(builder, "I am fine.", { prompt: "How are you?" })
  await claw.turn(painter, "It is red.")
  expect(claw.sent[2]).toMatchObject({ sessionKey: builder, presentation: "internal", message: expect.stringMatching(/^\[w.* Result of "Paint" from painter\. You needed it for "Chair" from lead, w.*\]\nIt is red\.$/) })
  await claw.turn(builder, "A red chair.")
  expect(claw.sent[3]).toMatchObject({ sessionKey: lead, createIfMissing: true, message: expect.stringContaining("A red chair.") })
  await claw.turn(lead, "Your chair is ready.")
  const { said, work } = await claw.state()
  expect(said.map((x: { text: string }) => x.text)).toEqual(["The builder has it.", "I am fine.", "Your chair is ready."])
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
  expect(claw.stopped).toEqual([session("builder")])
  await claw.turn(session("builder"), "The chair stands.")
  expect(claw.sent.length).toBe(1)
  expect((await claw.state()).work[0].status).toBe("cancelled")
})

test("open work, waiting work and results outlast a restart", async () => {
  const one = start({ agents: all("lead", "builder", "painter") })
  const stop = new AbortController()
  one.hooks.gateway_start({}, { abortSignal: stop.signal })
  for (const [to, title] of [["builder", "Chair"], ["builder", "Table"], ["painter", "Paint"]]) await one.use(lead, "hand_over", { to, title, message: `${title}!` })
  await one.turn(session("painter"), "Painted.")
  // The turn is broken off, which is no result. OpenClaw calls gateway_stop only later.
  await one.turn(session("builder"), "", { act: async () => stop.abort(), success: false })
  one.sent.push = () => {
    throw new Error("Gateway is shutting down")
  }
  await one.use(lead, "ask", { to: "painter", message: "Which red?" })
  one.hooks.gateway_stop()
  const two = start({ agents: all("lead", "builder", "painter") }, { dir: one.dir })
  two.hooks.gateway_start({}, {})
  await Bun.sleep(5)
  expect(two.sent.map((m) => m.sessionKey)).toEqual([session("builder"), session("builder"), session("painter"), lead])
  expect(two.sent.map((m) => m.message)).toEqual([expect.stringContaining('restarted while you worked on "Chair"'), expect.stringContaining("Table!"), expect.stringContaining("Which red?"), expect.stringContaining("Painted.")])
  await two.turn(session("builder"), "A chair.")
  await two.turn(session("builder"), "A table.")
  expect((await two.state()).work.map((x: { text: string }) => x.text)).toEqual(["A chair.", "A table.", "Painted.", ""])
})

test("work that arrives during the start comes once, and two first messages come one after the other", async () => {
  const claw = start({ agents: {}, events: [mail] }, { refuse: 1 })
  for (const text of ["One", "Two"]) await claw.event({ capability: "mail", name: "received", payload: { customer: 42, text } })
  claw.hooks.gateway_start({}, {})
  await Bun.sleep(700)
  expect(claw.sent.map((m) => /"text":"(\w+)"/.exec(m.message)?.[1])).toEqual(["One", "Two"])
})

test("an agent tells the owner something while it works for another one", async () => {
  const claw = start({ agents: { ...all("lead"), robot: { ...rules.files, answers: true } } })
  const key = session("robot", "room=2")
  expect(await claw.use(key, "tell_owner", { message: "Somebody fell." })).toStartWith("The owner has it")
  expect(claw.notices).toEqual([{ sessionKey: key, text: "Somebody fell." }])
  expect((await claw.state()).said).toEqual([{ agent: "robot", text: "Somebody fell.", conversation: "room=2" }])
})

test("an agent has only the tools that it may use", async () => {
  const claw = start({ agents: { ...all("lead", "desk"), visitor: rules.files } })
  for (const name of ["send_message", "ask", "hand_over", "cancel"]) expect(await claw.use("agent:visitor:main", name, { to: "lead", message: "Hi", title: "Hi", work: "Hi" })).toBeUndefined()
})

test("a schedule brings its work to the main chat, one time after the other", async () => {
  const claw = start({ agents: {}, schedules: [{ ...daily, timezone: "UTC" }] })
  const come = async () => {
    expect(claw.hooks.before_agent_reply({}, { sessionKey: "agent:lead:agent-system-daily", jobId: "j" }).handled).toBe(true)
    await Bun.sleep(1)
    return claw.sent.length
  }
  expect([await come(), await come()]).toEqual([1, 1])
  await claw.turn(lead, "The report.")
  expect(await come()).toBe(2)
  expect((await claw.state()).runs).toEqual({ j: 3 })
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

test("urgent work reaches an agent that works, and has an answer of its own", async () => {
  const robot = session("robot")
  const claw = start({ agents: { ...all("lead", "robot"), robot: { ...all("lead").lead, answers: true } } }, { busy: robot })
  await claw.use(lead, "hand_over", { to: "robot", title: "Clean", message: "Clean." })
  await claw.turn(robot, "It is clean.", {
    act: async () => {
      expect(await claw.use(lead, "hand_over", { to: "robot", title: "Fire", message: "Smoke!", urgent: true })).toStartWith("robot has it")
      const id = /^\[(w\w+) Urgent work "Fire" from lead\./.exec(claw.steered[0])?.[1]
      expect(await claw.use(robot, "reply", { work: "w00000000", message: "Hm." })).toStartWith("You have no work")
      expect(await claw.use(robot, "reply", { work: id, message: "It is out." })).toStartWith("Done.")
    },
  })
  expect(claw.sent.slice(1).map((m) => m.message.split("\n")[1])).toEqual(["It is out.", "It is clean."])
  // In another conversation, the agent does something else.
  await claw.use(session("lead", "room=2"), "send_message", { to: "robot", message: "Smoke!", urgent: true })
  expect([claw.steered.length, claw.sent[3].sessionKey]).toEqual([1, session("robot", "room=2")])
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
  expect([sessionKey, deliveryContext]).toEqual([session("support"), { channel: "telegram", to: "7" }])
  await claw.turn(sessionKey, "A fire!")
  expect(await claw.state()).toMatchObject({ said: [{ agent: "support", text: "A fire!" }], work: [{ status: "done" }] })
})
