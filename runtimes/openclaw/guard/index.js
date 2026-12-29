import { AsyncResource } from "node:async_hooks";
import { readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { definePluginEntry } from "openclaw/plugin-sdk/plugin-entry";

const text = (content) =>
  typeof content === "string" ? content : (content ?? []).filter((x) => x.type === "text").map((x) => x.text).join("\n");
const target = (key) => /^agent:([^:]+)/.exec(key ?? "")?.[1];

/** session is where an agent keeps one conversation, such as customer=42, or its main one. */
export const session = (agent, conversation) => `agent:${agent}:${conversation ? `c-${Buffer.from(conversation).toString("hex")}` : "main"}`;
export const conversationOf = (key) => Buffer.from(/^agent:[^:]+:c-([0-9a-f]+)$/.exec(key ?? "")?.[1] ?? "", "hex").toString();

/** conversation reads from an event which one it belongs to, or returns nothing. */
export function conversation(field, payload) {
  const v = payload?.[field];
  const value = typeof v === "string" ? v.trim() : Number.isSafeInteger(v) ? String(v) : "";
  return value && value.length <= 200 && !/[\0-\x1f]/.test(value) ? `${field}=${value}` : undefined;
}

/** meant lists the triggers that an event is for. */
export const meant = (events, e) =>
  events.filter((t) => t.capability === e.capability && t.names.includes(e.name) && Object.entries(t.match ?? {}).every(([k, v]) => JSON.stringify(e.payload?.[k]) === JSON.stringify(v)));

// What an agent can do with others, by tool.
const KINDS = { send_message: ["send", "write to"], ask: ["request", "ask"], hand_over: ["delegate", "delegate to"] };

/** decide returns undefined to let a call through. rules holds one entry per agent. */
export function decide(rules, agent, tool, params) {
  const own = Object.hasOwn(rules, agent ?? "") ? rules[agent] : undefined;
  const refuse = (blockReason) => ({ block: true, blockReason });
  if (!own) return refuse("This agent is not part of the agent system.");
  if (tool === "cancel") return undefined;
  if (Object.hasOwn(KINDS, tool)) {
    const [kind, verb] = KINDS[tool];
    return own[kind].includes(params.to) ? undefined : refuse(`You may not ${verb} ${params.to || "nobody"}.`);
  }
  // OpenClaw as it comes: only the tools that the file lists have rules, and
  // its helpers are the agent itself.
  if (own.full && tool === "sessions_spawn" && params.agentId && params.agentId !== agent) return refuse(`Use hand_over to reach ${params.agentId}.`);
  if (own.full && !Object.hasOwn(own.tools, tool)) return undefined;
  const effect = Object.hasOwn(own.tools, tool) ? own.tools[tool] : own.open.some((s) => tool.startsWith(s + "__")) ? "allow" : "deny";
  if (effect === "allow") return undefined;
  if (effect !== "ask") return refuse(`The agent system file does not allow ${tool} for this agent.`);
  return {
    requireApproval: {
      title: `${agent}: ${tool}`.slice(0, 80),
      description: JSON.stringify(params).slice(0, 500),
      severity: "warning",
      allowedDecisions: ["allow-once", "deny"],
      timeoutMs: 600_000,
    },
  };
}

/** fits reports why a value does not match a schema, or nothing. */
export function fits(schema, v, at = "data") {
  if (schema.enum && !schema.enum.some((x) => JSON.stringify(x) === JSON.stringify(v))) return `${at} is not one of the listed values`;
  const kind = Array.isArray(v) ? "array" : v === null ? "null" : typeof v;
  if (schema.type === "integer" ? !Number.isInteger(v) : schema.type !== kind) return `${at} must be ${schema.type}`;
  if (v < schema.minimum || v > schema.maximum) return `${at} is out of range`;
  const size = kind === "string" ? [...v].length : v.length;
  if (size < (schema.minLength ?? schema.minItems) || size > (schema.maxLength ?? schema.maxItems)) return `${at} has the wrong length`;
  if (kind === "array") for (const [i, x] of v.entries()) if (schema.items && fits(schema.items, x, `${at}[${i}]`)) return fits(schema.items, x, `${at}[${i}]`);
  if (kind === "object") {
    const known = schema.properties ?? {};
    for (const k of schema.required ?? []) if (!Object.hasOwn(v, k)) return `${at}.${k} is missing`;
    for (const [k, x] of Object.entries(v)) {
      const why = Object.hasOwn(known, k) ? fits(known[k], x, `${at}.${k}`) : schema.additionalProperties === false ? `${at}.${k} is unknown` : undefined;
      if (why) return why;
    }
  }
  return undefined;
}

/** wrong says why an answer cannot be the end of a piece of work. */
export function wrong(schema, answer) {
  if (!schema || answer.startsWith(FAILED)) return undefined;
  const block = /```json\s*([\s\S]*?)```\s*$/.exec(answer)?.[1];
  if (!block) return "The answer must end with a JSON code block.";
  try {
    return fits(schema, JSON.parse(block));
  } catch {
    return "The JSON code block is not valid JSON.";
  }
}
const FAILED = "FAILED:";

/** Talk counts what each agent starts with others. Two agents could keep each other busy for ever. */
export class Talk {
  #sent = new Map(); // Times of the messages in the last hour, by agent.

  /** over counts a message, or says that there were very many already. */
  over(agent, now = Date.now()) {
    const sent = (this.#sent.get(agent) ?? []).filter((t) => now - t < HOUR_MS);
    this.#sent.set(agent, sent);
    return sent.length >= MOST || !sent.push(now);
  }
  allow(agent) {
    this.#sent.delete(agent);
  }
}
const HOUR_MS = 60 * 60_000;
const MOST = 200;
const OWNED = "agent-system:";

/** jobs turns the schedules of the agent system file into OpenClaw jobs. */
export function jobs(schedules, groups = {}) {
  const job = (s, agent, expr, i) => ({
    declarationKey: `${OWNED}${s.name}:${i}${agent === s.agent ? "" : `:${agent}`}`,
    name: s.title || s.name,
    description: `Schedule "${s.name}" of the agent system file`,
    agentId: agent,
    enabled: !s.paused,
    schedule: { kind: "cron", expr, tz: s.timezone, staggerMs: 0 },
    // Results of other agents come back to a session that lasts. An isolated
    // job would never see them. An urgent message must not wait for the main chat.
    sessionTarget: s.title || s.urgent ? `session:agent-system-${s.name}` : "main",
    wakeMode: "now",
    payload: { kind: "agentTurn", message: s.message },
    delivery: { mode: "announce", channel: "last", bestEffort: true },
  });
  return schedules.flatMap((s) => (groups[s.agent] ?? [s.agent]).flatMap((agent) => s.cron.map((expr, i) => job(s, agent, expr, i))));
}

/**
 * Work follows what agents do for each other, for schedules and for events.
 * key is the session in which an agent does it, and from says who waits for the result.
 */
export class Work {
  all = [];
  #turn = 0;
  #last = new Map(); // When each agent was chosen last.
  #kept = new Map(); // Who takes part in a named conversation, by group.

  start(item) {
    const x = { id: `w${crypto.randomUUID().slice(0, 8)}`, title: "", status: "working", text: "", conversation: "", ...item };
    if (this.all.length >= 1000) this.all.splice(Math.max(0, this.all.findIndex((o) => o.status !== "working")), 1);
    this.all.push(x);
    return x;
  }
  /** of finds the latest work of a session, and open all that is not finished. */
  of(key) {
    return this.all.findLast((x) => x.key === key);
  }
  open(key) {
    return this.all.filter((x) => x.key === key && x.status === "working");
  }
  /** choose finds the agent of a group for new work: the one with the least of it, then the one that rested longest. */
  choose(group, agents, conversation) {
    const place = `${group} ${conversation}`;
    let who = conversation && this.#kept.get(place);
    if (!agents.includes(who)) {
      const open = (a) => this.all.filter((x) => x.agent === a && x.status === "working").length;
      const last = (a) => this.#last.get(a) ?? 0;
      who = [...agents].sort((a, b) => open(a) - open(b) || last(a) - last(b))[0];
    }
    if (conversation) this.#kept.set(place, who);
    this.#last.set(who, ++this.#turn);
    return who;
  }
  /** seen notes which results a session has got. They are in its messages. */
  seen(key, messages) {
    const missing = this.all.filter((x) => x.from?.key === key && x.ended && !x.seen);
    if (!missing.length) return;
    const all = (messages ?? []).filter((m) => m.role === "user").map((m) => text(m.content)).join("\n");
    for (const x of missing) x.seen = all.includes(x.id);
  }
  /** waits says whether a session still expects a result. One that ended long ago got lost. */
  waits(key, now = Date.now()) {
    return this.all.some((x) => x.from?.key === key && !x.seen && !(x.ended && now - x.ended > LOST_MS));
  }
  /** answered takes the last answer of a turn and returns the work that ends with it. None does while a result is still to come. */
  answered(key, answer, ok, schema, now = Date.now()) {
    const open = this.open(key);
    // One turn can answer for several events of a conversation.
    for (const x of open) x.text = answer;
    if (this.waits(key, now)) return [];
    for (const x of open) {
      x.status = !ok || answer.startsWith(FAILED) || (x.title && wrong(schema, answer)) ? "failed" : "done";
      x.ended = now;
    }
    return open;
  }
  /** cancel ends work and everything that others do for it. */
  cancel(x) {
    Object.assign(x, { status: "cancelled", ended: Date.now(), seen: true });
    x.receipt?.cancel();
    for (const y of this.all) if (y.from?.key === x.key && y.status === "working") this.cancel(y);
  }
  /** busy says whether the work of an earlier time is still open. */
  busy(key, now = Date.now()) {
    return this.open(key).some((x) => !x.text || this.waits(key, now));
  }
}
const LOST_MS = 10 * 60_000;

export default definePluginEntry({
  id: "agent-system-guard",
  name: "Agent system guard",
  description: "Carries messages and work between the agents of an agent system file, and enforces its rules.",
  register(api) {
    const { agents: rules, groups = {}, schedules = [], events = [] } = api.pluginConfig;
    const said = [];
    const runs = {}; // How often each schedule came up, also when it was skipped.
    const work = new Work();
    // Open work and results that nobody has got yet outlast a restart.
    const file = join(api.runtime.state.resolveStateDir(), "agent-system-work.json");
    try {
      work.all = JSON.parse(readFileSync(file, "utf8"));
    } catch {}
    const save = () => {
      writeFileSync(`${file}.new`, JSON.stringify(work.all.map(({ receipt, ...x }) => x)), { mode: 0o600 });
      renameSync(`${file}.new`, file);
    };
    let stopping = false;
    const own = new Map(schedules.filter((s) => s.title || s.urgent).flatMap((s) => (groups[s.agent] ?? [s.agent]).map((a) => [`agent:${a}:agent-system-${s.name}`, s])));
    const times = new Map(); // Who takes the work of a schedule for a group this time.
    const talking = (key) => conversationOf(key) || work.of(key)?.conversation || "";
    // A turn that starts inside another one takes over its sender. OpenClaw then
    // renames the tools of the agent. So turns start outside of all others.
    const outside = new AsyncResource("agent-system-guard");
    /** run brings a message into a session of an agent and says whether that worked. An urgent one goes into the first of the busy sessions. */
    const run = async (key, message, { busy = [], more, item } = {}) => {
      // An agent that works sees it after its current tool call.
      for (const k of busy) if ((await api.session.workflow.steerActiveRun({ sessionKey: k, text: message }).catch(() => undefined))?.steered) return true;
      const to = { agentId: target(key), sessionKey: key, createIfMissing: true, ...more };
      for (let tries = 0; ; tries++) {
        let why;
        try {
          const receipt = outside.runInAsyncScope(() => api.runtime.system.enqueueSessionEvent(message, to));
          const { ok, error } = await receipt.accepted;
          if (ok) {
            if (item) follow(item, receipt);
            return true;
          }
          why = error;
        } catch (e) {
          why = e.message;
        }
        // OpenClaw takes no work in its first seconds, so what arrives then waits.
        if (/startup/.test(why) && tries < 240) {
          await new Promise((next) => setTimeout(next, 500));
          continue;
        }
        api.logger.error(`${key} did not get a message: ${why}`);
        return false;
      }
    };
    /** follow notices when a turn could not even begin. All others end with agent_end. */
    const follow = (item, receipt) => {
      item.receipt = receipt;
      receipt.settled.then(
        ({ status, error }) => {
          if (status === "completed" || stopping || item.status !== "working" || item.text) return;
          finish(work.answered(item.key, `${FAILED} ${error ?? status}`, false));
        },
        () => {},
      );
    };
    /** finish gives results back to those who wait for them. */
    const finish = (done) => {
      save();
      for (const x of done) if (x.from) back(x);
    };
    const back = async (x) => {
      const message = `[Result of ${x.title ? `"${x.title}"` : "your question"} from ${x.agent}, ${x.id}]\n${x.text}`;
      x.given = await run(x.from.key, message, { busy: x.urgent ? [x.from.key] : [] });
      save();
    };
    /** working lists the sessions in which an agent does work that belongs to a conversation, the latest first. */
    const working = (agent, conversation) => work.all.filter((x) => x.agent === agent && x.status === "working" && x.conversation === conversation).map((x) => x.key).reverse();
    /** bring gives an agent a message for a conversation. An urgent one also reaches it while it works for somebody else. */
    const bring = (agent, conversation, message, urgent) => {
      const key = session(agent, conversation);
      return run(key, message, { busy: urgent ? [...working(agent, conversation), key] : [] });
    };
    /** hand starts work in a session of its own, so that an agent keeps its own tools and nothing else gets mixed in. */
    const hand = async (from, { to, title = "", message, urgent }) => {
      const conversation = talking(from.key);
      const others = groups[to]?.filter((a) => a !== from.agent);
      if (others?.length === 0) return `Nobody else is in ${to}.`;
      const agent = others ? work.choose(to, others, conversation) : to;
      const x = work.start({ agent, title, conversation, urgent, from, key: `agent:${agent}:task-${crypto.randomUUID()}` });
      save();
      if (await run(x.key, `[${title ? `Work "${title}"` : "Question"} from ${from.agent}. Your last answer goes back.]\n${message}`, { item: x })) return `${agent} has it as ${x.id}. The result arrives as a message.`;
      Object.assign(x, { status: "failed", seen: true, ended: Date.now() });
      save();
      return `Not delivered to ${agent}.`;
    };
    const send = async (from, { to, message, urgent }) => {
      const others = groups[to]?.filter((a) => a !== from.agent) ?? [to];
      if (!others.length) return `Nobody else is in ${to}.`;
      const got = await Promise.all(others.map((a) => bring(a, talking(from.key), `[Message from ${from.agent}. It needs no answer.]\n${message}`, urgent)));
      const missed = others.filter((_, i) => !got[i]);
      return missed.length ? `Not delivered to ${missed.join(", ")}.` : "Sent.";
    };
    const cancel = (from, { work: which }) => {
      const x = work.all.findLast((x) => x.from?.agent === from.agent && x.status === "working" && [x.id, x.title].includes(which));
      if (!x) return `You have no open work ${which}.`;
      work.cancel(x);
      save();
      return "Cancelled.";
    };
    /** notice shows the owner a text in the main chat of an agent. The agent does not see it. */
    const notice = async (agent, text) => {
      api.logger.warn(text);
      said.push({ agent, text });
      const generation = await api.runtime.system.captureSessionGeneration({ agentId: agent, sessionKey: session(agent) });
      if (generation) await api.runtime.system.postSessionNotice({ generation, notice: { type: "question", text }, idempotencyKey: crypto.randomUUID(), deliver: {} });
    };
    const talk = new Talk();
    const held = new Map(); // What waits until the owner agrees, by agent.
    api.registerCommand({
      name: "allow-messages",
      description: "Let an agent go on that sent very many messages",
      acceptsArgs: true,
      handler: async ({ args }) => {
        const agent = args?.trim();
        const waiting = held.get(agent);
        if (!waiting) return { text: `Nothing waits${agent ? ` from ${agent}` : ""}.` };
        held.delete(agent);
        talk.allow(agent);
        for (const go of waiting) await go();
        return { text: `${agent} may send ${MOST} more messages.` };
      },
    });
    const words = { type: "string" };
    const about = { to: { type: "string", description: "The name in backquotes from your instructions." }, message: words, urgent: { type: "boolean", description: "True only if it cannot wait for what the other one does now." } };
    /** tool offers something to the agents that may use it. */
    const tool = (name, kind, description, properties, required, does) =>
      api.registerTool(
        (ctx) =>
          !kind.some((k) => rules[ctx.agentId]?.[k]?.length)
            ? null
            : {
                name,
                label: name,
                description,
                parameters: { type: "object", properties, required, additionalProperties: false },
                execute: async (_id, params) => {
                  // What an agent does because of something urgent is urgent too.
                  const from = { agent: ctx.agentId, key: ctx.sessionKey };
                  const go = () => does(from, { ...params, urgent: params.urgent || work.open(from.key).some((x) => x.urgent) });
                  const answer = (text) => ({ content: [{ type: "text", text }], details: {} });
                  if (name === "cancel" || !(held.has(from.agent) || talk.over(from.agent))) return answer(await go());
                  if (!held.has(from.agent)) {
                    held.set(from.agent, []);
                    const question = `${from.agent} sent ${MOST} messages in an hour. This can be a loop, or simply a lot of work. Type /allow-messages ${from.agent} to let it go on?`;
                    notice(from.agent, question).catch((e) => api.logger.error(e.message));
                  }
                  held.get(from.agent).push(go);
                  return answer("You sent very many messages. This one waits until the owner agrees. Do not send it again.");
                },
              },
        { name },
      );
    tool("send_message", ["send"], "Tell another agent something, or all others of a group. It needs no answer.", about, ["to", "message"], send);
    tool("ask", ["request"], "Ask another agent. The answer arrives as a message.", about, ["to", "message"], (from, p) => hand(from, { ...p, title: "" }));
    tool("hand_over", ["delegate"], "Give work to another agent. The result arrives as a message.", { ...about, title: { type: "string", description: "A few words." } }, ["to", "title", "message"], (from, p) =>
      hand(from, { ...p, title: p.title.trim() || "Work" }),
    );
    tool("cancel", ["request", "delegate"], "Take back work that you gave away.", { work: { type: "string", description: "Its title or number." } }, ["work"], async (from, p) => cancel(from, p));
    // What was open before a restart goes on. The agent looks first at what is done already.
    api.on("gateway_start", () => {
      const open = new Set(work.all.filter((x) => x.status === "working" && !work.waits(x.key)).map((x) => x.key));
      for (const key of open) run(key, "[OpenClaw was restarted while you worked. Check what is done already, then go on.]");
      for (const x of work.all) if (x.from && x.ended && x.status !== "cancelled" && !x.given) back(x);
    });
    api.on("gateway_stop", () => {
      stopping = true;
    });
    /** mine says whether this agent does the work of a schedule. The job of each agent of a group comes up at the same time. */
    const mine = (s, agent, now = Date.now()) => {
      const agents = groups[s.agent];
      if (!agents) return !work.busy(`agent:${agent}:agent-system-${s.name}`);
      let t = times.get(s.name);
      if (!t || now - t.at > 30_000 || t.came.has(agent)) {
        const busy = agents.some((a) => work.busy(`agent:${a}:agent-system-${s.name}`));
        times.set(s.name, (t = { at: now, came: new Set(), who: busy ? undefined : work.choose(s.agent, agents) }));
      }
      t.came.add(agent);
      return t.who === agent;
    };
    /** begin starts the work of an event. Its last answer goes where the owner last talked to the agent. */
    const begin = async (key, agent, t, message, conversation = "") => {
      const item = work.start({ key, agent, title: t.title, schedule: t.name, urgent: t.urgent, conversation });
      save();
      const chat = await api.runtime.agent.session.getSessionEntryAsync({ agentId: agent, sessionKey: session(agent) }).catch(() => undefined);
      if (await run(key, message, { item, busy: t.urgent ? [key] : [], more: chat?.deliveryContext && { deliveryContext: chat.deliveryContext } })) return;
      Object.assign(item, { status: "failed", ended: Date.now() });
      save();
    };
    /** arrived passes on something that happened outside. */
    const arrived = (e) => {
      for (const t of meant(events, e)) {
        const place = t.conversation && conversation(t.conversation, e.payload);
        if (t.conversation && !place) {
          const note = `The trigger ${t.name} got an event that does not say which ${t.conversation} it belongs to. Nobody got it.`;
          notice((groups[t.agent] ?? [t.agent])[0], note).catch((e) => api.logger.error(e.message));
          continue;
        }
        const all = e.agent ? [e.agent] : (groups[t.agent] ?? [t.agent]);
        const message = `${t.message ? `${t.message}\n\n` : ""}Event ${e.name}: ${JSON.stringify(e.payload ?? {})}`;
        for (const a of t.title && all.length > 1 ? [work.choose(t.agent, all, place)] : all) {
          const key = t.title && !place ? `agent:${a}:event-${crypto.randomUUID()}` : session(a, place);
          if (t.title) begin(key, a, t, message, place);
          else bring(a, place ?? "", message, t.urgent);
        }
      }
    };
    api.on("before_tool_call", (event, ctx) => decide(rules, ctx.agentId, event.toolName, event.params));
    api.on("cron_reconciled", async (_event, ctx) => {
      const cron = ctx.getCron?.();
      if (!cron) return;
      const wanted = jobs(schedules, groups);
      for (const j of wanted) await cron.add(j);
      for (const j of await cron.list({ includeDisabled: true }))
        if (j.declarationKey?.startsWith(OWNED) && !wanted.some((w) => w.declarationKey === j.declarationKey)) await cron.remove(j.id);
    });
    api.on(
      "before_agent_reply",
      (_event, ctx) => {
        runs[ctx.jobId] = (runs[ctx.jobId] ?? 0) + 1;
        const s = own.get(ctx.sessionKey);
        if (!s) return undefined;
        if (!s.title) {
          bring(target(ctx.sessionKey), "", s.message, true);
          return { handled: true, reason: "The main chat has the message." };
        }
        if (!mine(s, target(ctx.sessionKey))) return { handled: true, reason: `Another agent does "${s.name}", or the work of an earlier time is still open.` };
        work.start({ key: ctx.sessionKey, agent: target(ctx.sessionKey), title: s.title, schedule: s.name, urgent: s.urgent });
        save();
        return undefined;
      },
      { eligibleTriggers: ["cron"] },
    );
    api.on("before_agent_finalize", (event, ctx) => {
      work.seen(ctx.sessionKey, event.messages);
      // A question has no title. Its answer is free text.
      const why = work.open(ctx.sessionKey).some((x) => x.title) && !work.waits(ctx.sessionKey) && wrong(rules[ctx.agentId]?.result, event.lastAssistantMessage ?? "");
      return why ? { action: "revise", reason: `${why} Answer again with data that fits the schema in your instructions.` } : undefined;
    });
    api.on("agent_end", (event, ctx) => {
      if (stopping) return;
      const answer = text(event.messages.findLast((m) => m.role === "assistant")?.content);
      work.seen(ctx.sessionKey, event.messages);
      finish(work.answered(ctx.sessionKey, answer, event.success, rules[ctx.agentId]?.result));
      // Work for another agent is between the two. The owner sees everything else.
      if (answer && !work.of(ctx.sessionKey)?.from && !ctx.sessionKey?.includes(":subagent:")) said.push({ agent: ctx.agentId, text: answer, conversation: talking(ctx.sessionKey) });
    });
    api.registerHttpRoute({
      path: "/agent-system-guard/state",
      auth: "gateway",
      match: "exact",
      handler: async (_req, res) => {
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify({ said, work: work.all.map(({ receipt, ...x }) => x), runs }));
        return true;
      },
    });
    api.registerHttpRoute({
      path: "/agent-system-guard/event",
      auth: "gateway",
      match: "exact",
      handler: async (req, res) => {
        let body = "";
        for await (const part of req) if ((body += part).length > 1 << 20) break;
        let e;
        try {
          e = JSON.parse(body);
        } catch {}
        res.statusCode = e?.capability && e.name ? 202 : 400;
        if (res.statusCode === 202) arrived(e);
        res.end();
        return true;
      },
    });
  },
});
