// Holds one connection to the gateway, so that OpenClaw knows somebody can
// approve calls. Reads one request per line and writes one response per line.
import { createInterface } from "node:readline";

const { OPENCLAW_GATEWAY_PORT: port, OPENCLAW_GATEWAY_TOKEN: token } = process.env;
const ws = new WebSocket(`ws://127.0.0.1:${port}`);
const request = (id, method, params) => ws.send(JSON.stringify({ type: "req", id, method, params }));
ws.onmessage = ({ data }) => {
  const m = JSON.parse(data);
  if (m.event === "connect.challenge") {
    request("connect", "connect", {
      minProtocol: 4,
      maxProtocol: 4,
      client: { id: "gateway-client", version: "0.1.0", platform: process.platform, mode: "backend" },
      role: "operator",
      scopes: ["operator.admin", "operator.approvals"],
      caps: ["approvals"],
      auth: { token },
    });
  } else if (m.type === "res") console.log(JSON.stringify({ id: m.id, ok: m.ok, payload: m.payload, error: m.error }));
};
ws.onclose = (e) => {
  console.error("closed", e.code, e.reason);
  process.exit(1);
};
createInterface({ input: process.stdin })
  .on("line", (line) => {
    const r = JSON.parse(line);
    request(r.id, r.method, r.params);
  })
  .on("close", () => process.exit(0));
