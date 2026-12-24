import { expect, mock, test } from "bun:test"

mock.module("openclaw/plugin-sdk/plugin-entry", () => ({ definePluginEntry: (x: unknown) => x }))
const { decide } = await import("./guard/index.js")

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
