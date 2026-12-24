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

export default definePluginEntry({
  id: "agent-system-guard",
  name: "Agent system guard",
  description: "Enforces the contacts and tool rules of an agent system file.",
  register(api) {
    const rules = api.pluginConfig.agents;
    const said = [];
    const work = new Map();
    api.on("before_tool_call", (event, ctx) => decide(rules, ctx.agentId, event.toolName, event.params));
    api.on("subagent_spawned", (event) => {
      work.set(event.childSessionKey, { agent: event.agentId, title: event.label ?? "", status: "working", text: "" });
    });
    api.on("before_agent_finalize", (event, ctx) => {
      const why = work.has(ctx.sessionKey) && wrong(rules[ctx.agentId]?.result, event.lastAssistantMessage ?? "");
      return why ? { action: "revise", reason: `${why} Answer again with data that fits the schema in your instructions.` } : undefined;
    });
    api.on("agent_end", (event, ctx) => {
      const last = [...event.messages].reverse().find((m) => m.role === "assistant");
      const answer = text(last?.content);
      const item = work.get(ctx.sessionKey);
      if (item) item.text = answer;
      else if (answer) said.push({ agent: ctx.agentId, text: answer });
    });
    api.on("subagent_ended", (event) => {
      const item = work.get(event.targetSessionKey);
      if (item) item.status = event.outcome !== "ok" || item.text.startsWith(FAILED) || wrong(rules[item.agent]?.result, item.text) ? "failed" : "done";
    });
    api.registerHttpRoute({
      path: "/agent-system-guard/state",
      auth: "gateway",
      match: "exact",
      handler: async (_req, res) => {
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify({ said, work: [...work.values()] }));
        return true;
      },
    });
  },
});
