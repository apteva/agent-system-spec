"""Enforces the tool rules of an agent system file."""

import json
from pathlib import Path

RULES = json.loads(Path(__file__).with_name("rules.json").read_text())


def decide(rules, tool, args):
    """Return nothing to let a call through."""
    name, effect = rules["tools"].get(tool, (tool, "deny"))
    if effect == "deny" and any(tool.startswith(p) for p in rules["open"]) and tool not in rules["tools"]:
        effect = "allow"
    if effect == "allow":
        return None
    if effect == "ask":
        # Each call has its own key, so that one yes never covers another call.
        return {"action": "approve", "message": f"{name} {json.dumps(args)[:500]}", "rule_key": f"{name} {json.dumps(args, sort_keys=True)}"}
    return {"action": "block", "message": f"The agent system file does not allow {name} for this agent."}


def register(ctx):
    ctx.register_hook("pre_tool_call", lambda tool_name="", args=None, **_: decide(RULES, tool_name, args or {}))
