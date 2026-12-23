import { test, expect } from "bun:test"
import { parseSystem,serializeSystem } from "./index"
import cases from "./examples/invalid.json"
for(const name of ["office","minimal","evolution"]) test(name,async()=>{
 const v=parseSystem(await Bun.file(import.meta.dir+"/examples/"+name+".agents.yaml").text())
 expect(parseSystem(serializeSystem(v))).toEqual(v)
 expect(parseSystem(JSON.stringify(v))).toEqual(v)
})
for(const part of cases) test("reject "+part,()=>{
 const doc="apiVersion: agentsystem/v1alpha1\nkind: System\nname: Project\n"+(part.startsWith("agents:")?"":"agents: {}\n")
 expect(()=>parseSystem(doc+part)).toThrow()
})

import { resolveAgent } from './index'
test("template behavior is inherited independently of capability grants", () => {
  const system = parseSystem(`apiVersion: agentsystem/v1alpha1
kind: System
name: Files
templates:
  staff:
    instructions: Report your findings.
    mode: cautious
    proactivity: 50
    capabilities: [files]
    permissions:
      files: {default: allow}
agents:
  reader: {template: staff, proactivity: 0}
capabilities: {files: {}}
`)
  expect(resolveAgent(system, "reader")).toEqual({
    template:"staff", name:"reader", instructions:"Report your findings.", mode:"cautious", proactivity: 0,
  })
  expect(system.agents.reader.instructions).toBeUndefined()
  expect(() => resolveAgent(system, "unknown")).toThrow()
})
test("oversized documents fail before parsing", () => {
  expect(() => parseSystem(" ".repeat(2 ** 21 + 1))).toThrow("2 MiB")
})

import { canInitiate, communicationEnabled } from "./index"
test("direct addressing and explicit peer permissions",async()=>{
 const load=async(name:string)=>parseSystem(await Bun.file(import.meta.dir+"/examples/"+name+".agents.yaml").text())
 const s=await load("office")
 const minimal=await load("minimal")
 expect(communicationEnabled(minimal)).toBe(true)
 expect(communicationEnabled({...minimal, agents:{}})).toBe(false)
 expect(communicationEnabled(s)).toBe(true)
 expect(canInitiate(s,"manager","delegate","file-manager")).toBe(true)
 expect(canInitiate(s,"file-manager","delegate","manager")).toBe(false)
 expect(canInitiate(s,"manager","send","file-manager")).toBe(false)
 s.policies={communication:"allow"}
 expect(canInitiate(s,"manager","publish","file-manager")).toBe(true)
 expect(canInitiate(s,"manager","reply","file-manager")).toBe(false)
 expect(canInitiate(s,"manager","request","manager")).toBe(false)
 expect(canInitiate(s,"constructor","request","manager")).toBe(false)
})

import {matchesText,parseScenario} from "./index"
test("portable scenarios round trip and reject invalid references or ambiguous checks",async()=>{
 const system=parseSystem(await Bun.file(import.meta.dir+"/examples/office.agents.yaml").text())
 const scenario=parseScenario(system,await Bun.file(import.meta.dir+"/examples/review.scenario.yaml").text())
 expect(parseSystem(serializeSystem({...system,scenarios:{review:scenario}})).scenarios?.review).toEqual(scenario)
 for(const change of [{input:{message:"test",agent:"invalid"}},{scope:{group:"missing"}},{limits:{duration:"2h"}},{expect:[]},{expect:[{critical:true}]},{expect:[{edge:{count:0},tool_called:{tool:"x"}}]},{script:[{agent:"manager",action:"reply",parent:"missing",message:"ok"}]}]){
   expect(()=>parseScenario(system,JSON.stringify({...scenario,...change}))).toThrow()
 }
})

test("evolution uses the deployed scenario suite and declared change categories", async()=>{
 const base=await Bun.file(import.meta.dir+"/examples/minimal.agents.yaml").text()
 const doc=base+"\nevolution: {mode: approval, allowed_changes: [instructions], protected: [permissions], verification: {pass_rate: 90, repetitions: 2}}"
 expect(parseSystem(serializeSystem(parseSystem(doc))).evolution?.verification?.pass_rate).toBe(90)
 for(const change of ["permissions","unknown"]) expect(()=>parseSystem(doc.replace("[instructions]","["+change+"]"))).toThrow()
 for(const change of ["mode: automatic","mode: always","mode: approval, verification: {repetitions: 21}","mode: approval, verification: {scenarios: missing}","mode: approval, verification: {pass_rate: 101}"])
  expect(()=>parseSystem(base+"\nevolution: {"+change+"}")).toThrow()
 expect(()=>parseSystem(base+"\npolicies: {max_agents: 0}")).toThrow()
})

test("events, follow-ups and input windows round trip without a script requirement",async()=>{
 const system=parseSystem(await Bun.file(import.meta.dir+"/examples/office.agents.yaml").text())
 const {parseScenario}=await import("./index")
 const c=parseScenario(system,await Bun.file(import.meta.dir+"/examples/events.scenario.yaml").text())
 expect(c.input.payload?.quantity).toBe(2)
 expect(parseScenario(system,JSON.stringify({...c,script:undefined})).timeline?.[0].after).toBe("5m")
 for(const patch of [{input:{kind:"webhook",source:"orders"}},{input:{kind:"approval",topic:"write",decision:"approve"}},{timeline:[{message:"later",after:"-5m"}]},{expect:[{observed:{after_input:3,action:"reply"}}]},{script:[{after_input:3,agent:"manager",action:"reply",message:"test"}]},{input:{kind:"agent_message",message:"hello",from:"missing"}}]){
 expect(()=>parseScenario(system,JSON.stringify({...c,...patch}))).toThrow()
 }
})

test("fixture drivers require a scoped inline run and unique evidence",async()=>{
 const system=parseSystem(await Bun.file(import.meta.dir+"/examples/office.agents.yaml").text())
 const agent=Object.keys(system.agents)[0]
 const input={kind:"driver",agent,one_way:true,topic:"thread",speed:4}
 const scope={agents:[agent]}
 const end={probe:{kind:"completion",id:"completed"}}
 const http={probe:{kind:"http",id:"status",status:201}}
 const fixture={input,scope,expect:[end,http,{tool_called:{tool:"find|list",suffix:true}}]}
 expect(parseScenario(system,JSON.stringify(fixture))).toEqual(fixture)
 expect(()=>parseSystem(JSON.stringify({...system,scenarios:{fixture}}))).toThrow()
 for(const change of [{expect:[http]},{expect:[end,end]},{scope:{}},{input:{...input,one_way:false}},{input:{...input,kind:"activation"}},{expect:[end,{probe:{kind:"http",id:"status",status:800}}]},{timeline:[input]},{input:{...input,command:"run"}},{input:{...input,speed:0.1}}]){
  expect(()=>parseScenario(system,JSON.stringify({...fixture,...change}))).toThrow()
 }
})

test("every input names its target and removed settings are refused", () => {
  const lead = {agent:"lead",message:"Hi"}
  const doc = {apiVersion:"agentsystem/v1alpha1",kind:"System",name:"Team",
    agents:{lead:{instructions:"Lead"},peer:{instructions:"Check"}},
    scenarios:{review:{input:lead,timeline:[{agent:"peer",message:"Check"},lead],expect:[{edge:{count:0}}]}}}
  const parsed = parseSystem(JSON.stringify(doc))
  expect(parseSystem(serializeSystem(parsed))).toEqual(parsed)
  const removed = [{entry:"lead"},{evaluation:{schedule:"daily"}},{policies:{approvals:[]}}]
  for (const change of removed) expect(()=>parseSystem(JSON.stringify({...doc,...change}))).toThrow()
  delete parsed.scenarios!.review.timeline![1].agent
  expect(()=>parseSystem(JSON.stringify(parsed))).toThrow()
})

test("tools answer in several ways and checks compare text and arguments", async () => {
  const system=parseSystem(await Bun.file(import.meta.dir+"/examples/office.agents.yaml").text())
  const c={input:{agent:"manager",message:"Find it"},
    mocks:{storage_read:{capability:"files",responses:[{match:{id:1},returns:"One",times:1},{fail:"Not found"}]}},
    expect:[{tool_called:{tool:"storage_read",with:{id:1}}},{response_received:{from:"manager",to:"@operator",starts_with:"Done",not_contains:"Sorry"}}]}
  expect(parseScenario(system,JSON.stringify(c))).toEqual(c as any)
  for (const mock of [{returns:"x",responses:[{returns:"y"}]},{responses:[{}]},{responses:[{fail:"x",set:{a:1}}]},{responses:Array(21).fill({returns:"x"})}])
    expect(()=>parseScenario(system,JSON.stringify({...c,mocks:{storage_read:mock}}))).toThrow()
  expect(()=>parseScenario(system,JSON.stringify({...c,expect:[{tool_called:{tool:"a",with:{id:1},before:"b"}}]}))).toThrow()
  const pair={from:"manager"}
  expect(matchesText({...pair,equals:"Done"}," Done\n")).toBe(true)
  expect(matchesText({...pair,starts_with:"Done"},"Not Done")).toBe(false)
  expect(matchesText({...pair,not_contains:"Sorry"},"Sorry, no")).toBe(false)
})

test("named evaluations select scenarios and protect verification gates",async()=>{
 const sample=await Bun.file(import.meta.dir+"/examples/evolution.agents.yaml").text()
 const named=sample.replace("scenarios: all","scenarios: [review]")
 expect(parseSystem(serializeSystem(parseSystem(named))).evaluations?.reviews.name).toBe("Review quality")
 for(const invalid of ["[]","[missing]","[all, review]","[review, review]","[review], archived: true"])
  expect(()=>parseSystem(named.replace("[review]",invalid))).toThrow()
})

test("judge defaults, model references and criteria",()=>{
  const base={apiVersion:"agentsystem/v1alpha1",kind:"System",name:"Purchases",agents:{},bindings:{models:{review:{provider:"local"}}}}
  const parse=(quality:unknown,mode="simulated")=>parseSystem(JSON.stringify({...base,evaluations:{test:{name:"Test",mode,quality}}}))
  expect(parse({model:"review",criteria:["correctness"]}).evaluations?.test.quality?.model).toBe("review")
  for(const q of [{model:"unknown"},{criteria:["bad"]},{criteria:["correctness","correctness"]},{minimum_score:101}])expect(()=>parse(q)).toThrow()
  expect(()=>parse({},"scripted")).toThrow()
})

test("an explicit template override does not imply generated roles",()=>{
 const doc=parseSystem(`apiVersion: agentsystem/v1alpha1
kind: System
name: Lab
agents:
  lead: {instructions: Manage, creation: {allow_generated: true, max_children: 1}}
  peer: {instructions: Review, creation: {templates: [checker], max_children: 1}}
templates:
  checker: {instructions: Check}`)
 expect(doc.agents.lead.creation?.templates).toBeUndefined()
 expect(doc.agents.peer.creation?.allow_generated).toBeUndefined()
 expect(parseSystem(serializeSystem(doc))).toEqual(doc)
})

const work=`apiVersion: agentsystem/v1alpha1
kind: System
name: Team
capabilities: {crm: {}}
agents:
  lead: {instructions: Lead, communication: {delegate: [desk]}}
  desk:
    instructions: Help
    capabilities: [crm]
    budget: {tokens: 200000, period: day}
    permissions: {crm: {default: allow, rules: [{effect: ask, permission: tool, resource: "delete_*"}]}}
triggers:
  customer: {agent: desk, capability: crm, events: [customer.created], match: {region: eu}}
policies: {budget: {cost_usd: 5, period: month}}
`
test("ask rules, triggers and budgets round trip",()=>{
  const doc=parseSystem(work)
  expect(doc.agents.desk.permissions?.crm.rules?.[0].effect).toBe("ask")
  expect(parseSystem(serializeSystem(doc))).toEqual(doc)
  for(const [from,to] of [["capability: crm, events","capability: mail, events"],["agent: desk","agent: other"],["[customer.created]","[]"],
    ["tokens: 200000, ",""],["cost_usd: 5, ",""],["period: day","period: hour"],["effect: ask","effect: maybe"]])
    expect(()=>parseSystem(work.replace(from,to))).toThrow()
})
test("scenarios cover work, the owner and budgets",()=>{
  const system=parseSystem(work)
  const base={input:{agent:"lead",message:"Go"},clock:"2026-03-01T10:00:00Z",usage:{desk:{tokens:190000}},
    timeline:[{kind:"answer",agent:"lead",message:"Yes"},{kind:"approval",decision:"approve",topic:"crm_delete_all",agent:"desk"}],
    script:[{agent:"lead",action:"delegate",id:"w",to:"desk",title:"Tidy",due:"2026-03-01T12:00:00Z",message:"Tidy",files:[{name:"rows.csv",text:"a,b"}]},
      {agent:"desk",action:"wait",parent:"w",message:"The export",until:"2026-03-01T11:00:00Z"},
      {agent:"desk",action:"progress",parent:"w",message:"Half"},
      {agent:"lead",action:"request",to:"@owner",message:"Go on?"},{agent:"desk",action:"accept",id:"own",title:"Check"},{agent:"lead",action:"cancel",parent:"w",message:"No"}],
    expect:[{work:{owner:"desk",status:"cancelled",progress:"half"}},{budget_reached:{agent:"desk",percent:80}},{agent_requested:{from:"lead",to:"@owner"}},{response_received:{from:"@owner",to:"lead",file:"rows"}}]}
  const parse=(patch:object)=>parseScenario(system,JSON.stringify({...base,...patch}))
  expect(parse({})).toEqual(base as any)
  for(const patch of [{usage:{other:{tokens:1}}},{timeline:[{kind:"answer",agent:"lead"}]},{input:{kind:"answer",agent:"lead",message:"x"},timeline:[]},
    {script:[{agent:"desk",action:"wait",message:"x"}]},{script:[{agent:"desk",action:"accept"}]},{input:{agent:"lead",message:"Go",files:[{name:"../a.pdf"}]}},{script:[{agent:"desk",action:"accept",title:"x",files:[{name:"a.pdf"}]}]},{script:[{agent:"desk",action:"progress",message:"x"}]},{script:[{agent:"lead",action:"delegate",to:"@owner",message:"x"}]},
    {script:[{agent:"lead",action:"delegate",to:"desk",message:"x",due:"tomorrow"}]},{expect:[{work:{owner:"x",status:"done"}}]},{expect:[{work:{owner:"desk",status:"late"}}]},
    {expect:[{budget_reached:{agent:"desk",percent:0}}]}])expect(()=>parse(patch)).toThrow()
})

test("the work example is valid",async()=>{
  const read=(name:string)=>Bun.file(import.meta.dir+"/examples/"+name+".yaml").text()
  const system=parseSystem(await read("work.agents"))
  expect(parseScenario(system,await read("work.scenario")).script).toHaveLength(5)
  const timed=await read("schedule.scenario")
  expect(parseScenario(system,timed).timeline).toHaveLength(1)
  expect(()=>parseScenario(system,timed.replace("topic: weekly_report, agent: lead","topic: weekly_report, agent: desk"))).toThrow()
})
