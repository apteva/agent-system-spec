import { definePluginEntry } from "openclaw/plugin-sdk/plugin-entry";

const text = (content) =>
  typeof content === "string" ? content : (content ?? []).filter((x) => x.type === "text").map((x) => x.text).join("\n");
const target = (key) => /^agent:([^:]+)/.exec(key ?? "")?.[1];

/** decide returns undefined to let a call through. rules holds one entry per agent. */
export function decide(rules, agent, tool, params) {
  const own = Object.hasOwn(rules, agent ?? "") ? rules[agent] : undefined;
  const refuse = (blockReason) => ({ block: true, blockReason });
  if (!own) return refuse("This agent is not part of the agent system.");
  if (tool === "sessions_yield") return undefined;
  // OpenClaw lets an agent see and cancel only the work that it gave away itself.
  if (tool === "subagents" && !own.full) return ["list", "cancel"].includes(params.action ?? "list") ? undefined : refuse("You may only list and cancel work.");
  // OpenClaw as it comes: only the tools that the file lists have rules.
  if (own.full && tool !== "sessions_spawn" && !Object.hasOwn(own.tools, tool)) return undefined;
  if (tool === "sessions_spawn") {
    // A child with a label is a delegation, one without is a request. An agent
    // that may only delegate means a delegation, so it gets its label here.
    const to = params.agentId;
    if (own.full && (!to || to === agent)) return undefined;
    const kind = params.label || (own.delegate.includes(to) && !own.request.includes(to)) ? "delegate" : "request";
    if (!to || !own[kind].includes(to)) return refuse(`You may not ${kind === "delegate" ? "delegate to" : "ask"} ${to || "yourself"}.`);
    if (kind === "request" || params.label) return undefined;
    return { params: { ...params, label: String(params.task ?? "").trim().split("\n")[0].slice(0, 80) || "Work" } };
  }
  if (tool === "sessions_send") {
    const to = params.agentId ?? target(params.sessionKey);
    if (!to || params.label || (params.sessionKey && target(params.sessionKey) !== to) || !own.send.includes(to)) return refuse(`You may not write to ${to || "this session"}.`);
    return undefined;
  }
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

  /** ask returns the question for the owner once an agent has sent very many messages. */
  ask(agent, tool, params, now = Date.now()) {
    if (tool !== "sessions_send" && tool !== "sessions_spawn") return undefined;
    const sent = (this.#sent.get(agent) ?? []).filter((t) => now - t < HOUR_MS);
    this.#sent.set(agent, sent);
    if (sent.length < MOST) {
      sent.push(now);
      return undefined;
    }
    return {
      title: `${agent} sent ${sent.length} messages in an hour`.slice(0, 80),
      description: `This can be a loop, or simply a lot of work. Allow ${MOST} more messages? The next one: ${String(params.message ?? params.task ?? "")}`.slice(0, 500),
      severity: "warning",
      allowedDecisions: ["allow-once", "deny"],
      timeoutMs: 600_000,
      onResolution: (decision) => {
        if (decision === "allow-once") this.#sent.set(agent, []);
      },
    };
  }
}
const HOUR_MS = 60 * 60_000;
const MOST = 200;
const OWNED = "agent-system:";

/** jobs turns the schedules of the agent system file into OpenClaw jobs. */
export function jobs(schedules) {
  return schedules.flatMap((s) =>
    s.cron.map((expr, i) => ({
      declarationKey: `${OWNED}${s.name}:${i}`,
      name: s.title || s.name,
      description: `Schedule "${s.name}" of the agent system file`,
      agentId: s.agent,
      enabled: !s.paused,
      schedule: { kind: "cron", expr, tz: s.timezone, staggerMs: 0 },
      // Results of other agents come back to a session that lasts. An isolated
      // job would never see them.
      sessionTarget: s.title ? `session:agent-system-${s.name}` : "main",
      wakeMode: "now",
      payload: { kind: "agentTurn", message: s.message },
      delivery: { mode: "announce", channel: "last", bestEffort: true },
    })),
  );
}

/** Work follows what agents do for each other and for schedules, by session. */
export class Work {
  items = new Map(); // The latest work of each session.
  all = [];
  #children = new Map(); // Session of a helper to the session that waits for it.

  start(session, agent, title, schedule, run) {
    const item = { run, agent, title, status: "working", text: "", schedule };
    this.items.set(session, item);
    this.all.push(item);
    if (this.all.length > 1000) this.all.shift();
  }
  spawned(child, parent, now = Date.now()) {
    if (parent) this.#children.set(child, { parent, ended: 0, now });
  }
  ended(child, now = Date.now()) {
    const c = this.#children.get(child);
    if (c) c.ended = now;
  }
  /** seen notes which results a session has got. They are in its messages. */
  seen(messages) {
    for (const m of messages ?? []) {
      this.#children.delete(m.provenance?.sourceSessionKey);
      for (const x of m.__openclaw?.subagentCompletions ?? []) this.#children.delete(x.sessionKey);
    }
  }
  /** waits says whether a session still expects a result. One that ended long ago got lost. */
  waits(session, now = Date.now()) {
    return [...this.#children.values()].some((c) => c.parent === session && !(c.ended && now - c.ended > LOST_MS));
  }
  /** answered takes the last answer of a turn. Scheduled work ends with it, unless a result is still to come. */
  answered(session, text, ok, schema) {
    const item = this.items.get(session);
    if (!item) return false;
    item.text = text;
    if (item.schedule && !this.waits(session)) item.status = this.result(item, ok, schema);
    return true;
  }
  result(item, ok, schema) {
    return !ok || item.text.startsWith(FAILED) || wrong(schema, item.text) ? "failed" : "done";
  }
  /** busy says whether the work of an earlier time is still open. */
  busy(session, now = Date.now()) {
    const item = this.items.get(session);
    return item?.status === "working" && (!item.text || this.waits(session, now));
  }
}
const LOST_MS = 10 * 60_000;

export default definePluginEntry({
  id: "agent-system-guard",
  name: "Agent system guard",
  description: "Enforces the contacts, tool rules and schedules of an agent system file.",
  register(api) {
    const { agents: rules, schedules = [] } = api.pluginConfig;
    const said = [];
    const runs = {}; // How often each schedule came up, also when it was skipped.
    const work = new Work();
    const titled = new Map(schedules.filter((s) => s.title).map((s) => [`agent:${s.agent}:agent-system-${s.name}`, s]));
    const talk = new Talk();
    api.on("before_tool_call", (event, ctx) => {
      const rule = decide(rules, ctx.agentId, event.toolName, event.params);
      const requireApproval = rule?.block ? undefined : talk.ask(ctx.agentId, event.toolName, event.params);
      return requireApproval ? { ...rule, requireApproval } : rule;
    });
    api.on("cron_reconciled", async (_event, ctx) => {
      const cron = ctx.getCron?.();
      if (!cron) return;
      const wanted = jobs(schedules);
      for (const j of wanted) await cron.add(j);
      for (const j of await cron.list({ includeDisabled: true }))
        if (j.declarationKey?.startsWith(OWNED) && !wanted.some((w) => w.declarationKey === j.declarationKey)) await cron.remove(j.id);
    });
    api.on(
      "before_agent_reply",
      (_event, ctx) => {
        runs[ctx.jobId] = (runs[ctx.jobId] ?? 0) + 1;
        const s = titled.get(ctx.sessionKey);
        if (!s) return undefined;
        if (work.busy(ctx.sessionKey)) return { handled: true, reason: `The work of an earlier "${s.name}" is still open.` };
        work.start(ctx.sessionKey, s.agent, s.title, s.name);
        return undefined;
      },
      { eligibleTriggers: ["cron"] },
    );
    api.on("subagent_spawned", (event, ctx) => {
      work.start(event.childSessionKey, event.agentId, event.label ?? "", undefined, event.runId);
      work.spawned(event.childSessionKey, ctx.requesterSessionKey);
    });
    api.on("before_agent_finalize", (event, ctx) => {
      work.seen(event.messages);
      const why = work.items.has(ctx.sessionKey) && !work.waits(ctx.sessionKey) && wrong(rules[ctx.agentId]?.result, event.lastAssistantMessage ?? "");
      return why ? { action: "revise", reason: `${why} Answer again with data that fits the schema in your instructions.` } : undefined;
    });
    api.on("agent_end", (event, ctx) => {
      const last = [...event.messages].reverse().find((m) => m.role === "assistant");
      const answer = text(last?.content);
      work.seen(event.messages);
      if (!work.answered(ctx.sessionKey, answer, event.success, rules[ctx.agentId]?.result) && answer) said.push({ agent: ctx.agentId, text: answer });
    });
    api.on("subagent_ended", (event) => {
      work.ended(event.targetSessionKey);
      const item = work.items.get(event.targetSessionKey);
      if (item) item.status = event.outcome === "killed" ? "cancelled" : work.result(item, event.outcome === "ok", rules[item.agent]?.result);
    });
    api.registerHttpRoute({
      path: "/agent-system-guard/state",
      auth: "gateway",
      match: "exact",
      handler: async (_req, res) => {
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify({ said, work: work.all, runs }));
        return true;
      },
    });
  },
});
