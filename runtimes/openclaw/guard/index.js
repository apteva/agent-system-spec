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
  if (["cancel", "reply", "tell_owner"].includes(tool)) return undefined;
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
    // The guard itself brings work and urgent messages to the main chat. For
    // these, the job only says when, in a session that nothing else uses.
    sessionTarget: s.title || s.urgent ? `session:agent-system-${s.name}` : "main",
    wakeMode: "now",
    payload: { kind: "agentTurn", message: s.message },
    delivery: { mode: "announce", channel: "last", bestEffort: true },
  });
  return schedules.flatMap((s) => (groups[s.agent] ?? [s.agent]).flatMap((agent) => s.cron.map((expr, i) => job(s, agent, expr, i))));
}

/**
 * Work follows what agents do for each other, for schedules and for events.
 * key is the session of the conversation, in which an agent can have several
 * pieces of work. from says who waits for the result: the agent, its session,
 * and the item it was working on, if any.
 */
export class Work {
  all = [];
  #turn = 0;
  #last = new Map(); // When each agent was chosen last.
  #kept = new Map(); // Who takes part in a named conversation, by group.
  #turns = new Map(); // What each session does now.

  start(item) {
    const x = { id: `w${crypto.randomUUID().slice(0, 8)}`, title: "", status: "working", text: "", conversation: "", ...item };
    if (this.all.length >= 1000) this.all.splice(Math.max(0, this.all.findIndex((o) => o.status !== "working")), 1);
    this.all.push(x);
    return x;
  }
  find(id) {
    return id && this.all.find((x) => x.id === id);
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

  /** begin notes that a session starts a turn, and which work or result it is about. */
  begin(key, run, prompt) {
    const now = this.#turns.get(key);
    // A second attempt of the same turn has the same number.
    if (now && run && now.run === run) return;
    this.#turns.set(key, { run, ids: [], late: new Map() });
    this.join(key, NUMBER.exec(prompt ?? "")?.[1]);
  }
  /** join adds work or a result to the turn of a session. late is its message, if the turn ran already. */
  join(key, id, late) {
    const x = this.find(id);
    const turn = this.#turns.get(key);
    if (!turn || (x?.key !== key && x?.from?.key !== key)) return;
    turn.ids.push(id);
    if (late) turn.late.set(id, late);
    if (x.key === key) x.begun = true;
    else x.seen = true;
  }
  /** about lists the open work that the answer of a turn is for. A result is about the work that needed it. */
  #about(key, turn) {
    const all = turn.ids.map((id) => this.find(id)).map((x) => (x?.key === key ? x : this.find(x?.from?.item)));
    return [...new Set(all)].filter((x) => x?.status === "working");
  }
  /** current is the work that a session does now. Something urgent comes before the rest. */
  current(key) {
    const turn = this.#turns.get(key);
    return turn && this.#about(key, turn).at(-1);
  }
  doing(key) {
    const turn = this.#turns.get(key);
    return turn ? this.#about(key, turn) : [];
  }
  /** inner says whether a turn is for another agent, so that its answer is not one for the owner. */
  inner(key) {
    const x = this.find(this.#turns.get(key)?.ids[0]);
    return !!(x?.key === key ? x : this.find(x?.from?.item))?.from;
  }
  /** end closes the turn of a session. It returns the work that ends with its answer, and messages that came too late for it. */
  end(key, { answer, ok, schema, got = "" }) {
    const turn = this.#turns.get(key);
    if (!turn) return { done: [], missed: [] };
    const missed = [...turn.late].filter(([id]) => !got.includes(id));
    for (const [id] of missed) {
      turn.ids = turn.ids.filter((x) => x !== id);
      const x = this.find(id);
      if (x?.key === key) x.begun = false;
      else if (x) x.seen = false;
    }
    const about = this.#about(key, turn);
    this.#turns.delete(key);
    for (const x of about) x.text = answer;
    return { done: this.close(about.filter((x) => !this.waits(x)), answer, ok, schema), missed };
  }
  /** close ends work with an answer. */
  close(items, answer, ok, schema) {
    for (const x of items) Object.assign(x, { text: answer, status: !ok || answer.startsWith(FAILED) || (x.title && wrong(schema, answer)) ? "failed" : "done", ended: Date.now() });
    return items;
  }
  /** waits says whether work still needs the result of another agent. */
  waits(x) {
    return this.all.some((y) => y.from?.item === x.id && !y.seen);
  }
  /** cancel ends work and everything that others do for it. */
  cancel(x) {
    Object.assign(x, { status: "cancelled", ended: Date.now(), seen: true });
    x.receipt?.cancel?.();
    for (const y of this.all) if (y.from?.item === x.id && y.status === "working") this.cancel(y);
  }
  /** busy says whether the work of an earlier time is still open. */
  busy(schedule, agent) {
    return this.all.some((x) => x.schedule === schedule && x.agent === agent && x.status === "working");
  }
}
// The first word of each message about work. After an interruption, OpenClaw puts a note before it.
const NUMBER = /^(?:Note: [^\n]*\n\n)?\[(w[0-9a-f]{8}) /;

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
    let before = [...work.all]; // From before the last start.
    const save = () => {
      writeFileSync(`${file}.new`, JSON.stringify(work.all.map(({ receipt, ...x }) => x)), { mode: 0o600 });
      renameSync(`${file}.new`, file);
    };
    let stopping = false;
    const own = new Map(schedules.filter((s) => s.title || s.urgent).flatMap((s) => (groups[s.agent] ?? [s.agent]).map((a) => [`agent:${a}:agent-system-${s.name}`, s])));
    const times = new Map(); // Who takes the work of a schedule for a group this time.
    // A turn that starts inside another one takes over its sender. OpenClaw then
    // renames the tools of the agent. So turns start outside of all others.
    const outside = new AsyncResource("agent-system-guard");
    /**
     * run brings a message into a session of an agent and returns its receipt, or
     * nothing if that did not work. id is the work or the result that it is about.
     * An agent that works gets an urgent one after its current tool call, in the
     * words of late. quiet keeps the answer out of the chat of the owner.
     */
    const run = async (key, message, { id, urgent, late = message, quiet, more } = {}) => {
      const idempotencyKey = crypto.randomUUID();
      if (urgent && (await api.session.workflow.steerActiveRun({ sessionKey: key, text: late, idempotencyKey }).catch(() => undefined))?.steered) {
        if (id) work.join(key, id, message);
        save();
        return {};
      }
      // One after the other. Two first messages cannot both create a session.
      const mine = (lines.get(key) ?? Promise.resolve()).then(() => enqueue(key, message, idempotencyKey, quiet, more));
      lines.set(key, mine);
      return mine;
    };
    const lines = new Map(); // The last message on its way to each session.
    const enqueue = async (key, message, idempotencyKey, quiet, more) => {
      const agentId = target(key);
      for (let tries = 0; ; tries++) {
        let why;
        try {
          let to = { createIfMissing: true, ...more };
          // A session that does not exist yet has no chat either.
          if (quiet && (await api.runtime.agent.session.getSessionEntryAsync({ agentId, sessionKey: key })))
            to = { presentation: "internal", idempotencyKey, expectedTarget: await outside.runInAsyncScope(() => api.runtime.system.captureSessionEventTarget(agentId, key)) };
          const receipt = outside.runInAsyncScope(() => api.runtime.system.enqueueSessionEvent(message, { agentId, sessionKey: key, ...to }));
          const { ok, error } = await receipt.accepted;
          if (ok) return receipt;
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
        return undefined;
      }
    };
    /** settled calls back when a turn is over, however it went. */
    const settled = (receipt, then) => receipt?.settled?.then((o) => stopping || then(o), () => {});
    /** give brings work to its agent. It says who wants it and where the answer goes. */
    const give = async (x, message) => {
      const what = `${x.title ? `ork "${x.title}"` : "uestion"}${x.from ? ` from ${x.from.agent}` : ""}`;
      const [w, urgent] = x.title ? ["W", "Urgent w"] : ["Q", "Urgent q"];
      x.message = `[${x.id} ${w}${what}. Your last answer ${x.from ? "goes back" : "is the report"}.]\n${message}`;
      const late = `[${x.id} ${urgent}${what}. Do it first and answer with the tool reply. Then go on with what you did.]\n${message}`;
      save();
      return bringWork(x, x.message, late);
    };
    const bringWork = async (x, message, late) => {
      // What nobody asked for is a report to the owner, where they last talked to the agent.
      const chat = x.from ? undefined : await api.runtime.agent.session.getSessionEntryAsync({ agentId: x.agent, sessionKey: session(x.agent) }).catch(() => undefined);
      const receipt = await run(x.key, message, { id: x.id, urgent: x.urgent && late, late, quiet: !!x.from, more: chat?.deliveryContext && { deliveryContext: chat.deliveryContext } });
      if (!receipt) {
        if (stopping) return true; // It is saved and comes after the restart.
        Object.assign(x, { status: "failed", seen: true, ended: Date.now() });
        save();
        return false;
      }
      x.receipt = receipt;
      // Usually the end of the turn has closed the work or left it waiting. This is for turns that could not even begin.
      settled(receipt, ({ status, error, summary }) => {
        if (x.status !== "working" || x.text || work.waits(x)) return;
        const ok = status === "completed";
        finish(work.close([x], ok ? (summary ?? "") : `${FAILED} ${error ?? status}`, ok, rules[x.agent]?.result));
      });
      return true;
    };
    /** finish gives results back to those who wait for them. */
    const finish = (done) => {
      save();
      for (const x of done) if (x.from) back(x);
    };
    const back = async (x) => {
      const parent = work.find(x.from.item);
      const what = x.title ? `Result of "${x.title}"` : `Answer to "${x.question ?? "your question"}"`;
      const rest = parent ? ` You needed it for ${parent.title ? `"${parent.title}"` : "a question"}${parent.from ? ` from ${parent.from.agent}` : ""}, ${parent.id}.` : "";
      const receipt = await run(x.from.key, `[${x.id} ${what} from ${x.agent}.${rest}]\n${x.text}`, { id: x.id, urgent: x.urgent, quiet: !!parent?.from });
      const lost = () => {
        if (x.seen || stopping) return;
        x.seen = true;
        finish(parent?.status === "working" && !work.waits(parent) ? work.close([parent], `${FAILED} A result of ${x.agent} did not arrive.`, false) : []);
      };
      if (receipt) settled(receipt, lost);
      else lost();
    };
    /** bring gives an agent a message for a conversation. */
    const bring = (agent, conversation, message, urgent) => run(session(agent, conversation), message, { urgent });
    /** hand gives work to an agent in the same conversation. */
    const hand = async (from, { to, title = "", message, urgent }) => {
      const conversation = conversationOf(from.key);
      const others = groups[to]?.filter((a) => a !== from.agent);
      if (others?.length === 0) return `Nobody else is in ${to}.`;
      const agent = others ? work.choose(to, others, conversation) : to;
      const x = work.start({ agent, title, conversation, urgent, from, key: session(agent, conversation) });
      if (!title) x.question = message.replace(/\s+/g, " ").slice(0, 80);
      return (await give(x, message)) ? `${agent} has it as ${x.id}. The result arrives as a message.` : `Not delivered to ${agent}.`;
    };
    /** reply answers something urgent while the agent still has other work to do. */
    const reply = async (from, { work: which, message, failed }) => {
      const x = work.doing(from.key).find((x) => x.id === which);
      if (!x) return `You have no work ${which} now. Your last answer is enough.`;
      const answer = failed ? `${FAILED} ${message}` : message;
      const why = x.title && wrong(rules[from.agent]?.result, answer);
      if (why) return `${why} Answer again with data that fits the schema in your instructions.`;
      finish(work.close([x], answer, true));
      if (!x.from) notice(x.agent, answer).catch((e) => api.logger.error(e.message));
      return "Done. Go on with what you did before.";
    };
    const send = async (from, { to, message, urgent }) => {
      const others = groups[to]?.filter((a) => a !== from.agent) ?? [to];
      if (!others.length) return `Nobody else is in ${to}.`;
      const got = await Promise.all(others.map((a) => bring(a, conversationOf(from.key), `[Message from ${from.agent}. It needs no answer.]\n${message}`, urgent)));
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
    /** notice shows the owner a text in a chat of an agent. No turn starts or ends with it. */
    const notice = async (agent, text, key = session(agent)) => {
      api.logger.warn(text);
      said.push({ agent, text, conversation: conversationOf(key) });
      const generation = await api.runtime.system.captureSessionGeneration({ agentId: agent, sessionKey: key });
      if (generation) await api.runtime.system.postSessionNotice({ generation, notice: { type: "message", text }, idempotencyKey: crypto.randomUUID(), deliver: {} });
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
          !kind.some((k) => rules[ctx.agentId]?.[k] === true || rules[ctx.agentId]?.[k]?.length)
            ? null
            : {
                name,
                label: name,
                description,
                parameters: { type: "object", properties, required, additionalProperties: false },
                execute: async (_id, params) => {
                  // What an agent does because of something urgent is urgent too.
                  const now = work.current(ctx.sessionKey);
                  const from = { agent: ctx.agentId, key: ctx.sessionKey, item: now?.id };
                  const go = () => does(from, { ...params, urgent: params.urgent || now?.urgent });
                  const answer = (text) => ({ content: [{ type: "text", text }], details: {} });
                  if (!params.to || !(held.has(from.agent) || talk.over(from.agent))) return answer(await go());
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
    tool("reply", ["answers"], "Answer urgent work that reached you while you did something else. Your last answer is enough for all other work.", { work: { type: "string", description: "Its number, such as w1a2b3c4d." }, message: words, failed: { type: "boolean", description: "True if you could not do it." } }, ["work", "message"], reply);
    tool("tell_owner", ["answers"], "Tell the owner something at once and go on working. What you say in your last answer does not need it.", { message: words }, ["message"], async (from, p) => {
      await notice(from.agent, p.message, from.key);
      return "The owner has it. Go on.";
    });
    // What was open before a restart goes on. The agent looks first at what is done already.
    const resume = async (all) => {
      const results = all.filter((x) => x.from && x.ended && !x.seen);
      for (const x of all.filter((x) => x.status === "working" && !work.waits(x))) {
        x.text = "";
        const what = x.title ? `"${x.title}"` : "a question";
        await bringWork(x, x.begun ? `[${x.id} OpenClaw was restarted while you worked on ${what}. Check what is done already, then go on.]` : x.message);
      }
      for (const x of results) await back(x);
    };
    api.on("gateway_start", (_event, ctx) => {
      stopping = false;
      // OpenClaw breaks off all turns before it calls gateway_stop. That is no result.
      ctx?.abortSignal?.addEventListener("abort", () => (stopping = true));
      resume(before);
    });
    api.on("gateway_stop", () => {
      stopping = true;
      before = [...work.all];
    });
    /** mine says whether this agent does the work of a schedule. The job of each agent of a group comes up at the same time. */
    const mine = (s, agent, now = Date.now()) => {
      const agents = groups[s.agent];
      if (!agents) return !work.busy(s.name, agent);
      let t = times.get(s.name);
      if (!t || now - t.at > 30_000 || t.came.has(agent)) {
        const busy = agents.some((a) => work.busy(s.name, a));
        times.set(s.name, (t = { at: now, came: new Set(), who: busy ? undefined : work.choose(s.agent, agents) }));
      }
      t.came.add(agent);
      return t.who === agent;
    };
    /** begin starts the work of a schedule or an event. */
    const begin = (agent, t, message, conversation = "") => give(work.start({ key: session(agent, conversation), agent, title: t.title, schedule: t.name, urgent: t.urgent, conversation }), message);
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
          if (t.title) begin(a, t, message, place);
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
        const agent = target(ctx.sessionKey);
        if (!s) return undefined;
        if (!s.title) bring(agent, "", s.message, true);
        else if (mine(s, agent)) begin(agent, s, s.message);
        else return { handled: true, reason: `Another agent does "${s.name}", or the work of an earlier time is still open.` };
        return { handled: true, reason: "The main chat has it." };
      },
      { eligibleTriggers: ["cron"] },
    );
    api.on("before_prompt_build", (event, ctx) => {
      work.begin(ctx.sessionKey, ctx.runId, event.prompt);
      save();
    });
    api.on("before_agent_finalize", (event, ctx) => {
      // A question has no title. Its answer is free text.
      const why = work.doing(ctx.sessionKey).some((x) => x.title && !work.waits(x)) && wrong(rules[ctx.agentId]?.result, event.lastAssistantMessage ?? "");
      return why ? { action: "revise", reason: `${why} Answer again with data that fits the schema in your instructions.` } : undefined;
    });
    api.on("agent_end", (event, ctx) => {
      if (stopping) return;
      const key = ctx.sessionKey;
      const answer = text(event.messages.findLast((m) => m.role === "assistant")?.content);
      const got = event.messages.filter((m) => m.role !== "assistant").map((m) => text(m.content)).join("\n");
      const inner = work.inner(key);
      const { done, missed } = work.end(key, { answer, ok: event.success, schema: rules[ctx.agentId]?.result, got });
      finish(done);
      for (const [id, message] of missed) run(key, message, { id, quiet: inner });
      if (!answer || key?.includes(":subagent:")) return;
      // Work for another agent is between the two. The owner sees everything else.
      if (!inner) said.push({ agent: ctx.agentId, text: answer, conversation: conversationOf(key) });
      else if (done.some((x) => !x.from)) notice(ctx.agentId, answer).catch((e) => api.logger.error(e.message));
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
