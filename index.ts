import Ajv from 'ajv'
import { parseDocument, visit, stringify, isPair, isScalar } from 'yaml'
import schema from './system.schema.json'
import type { System, Agent, Budget, Pair, Scenario } from './types'
export * from './types'
const validate = new Ajv({ ownProperties: true }).compile<System>(schema)

function readDocument(source: string): unknown {
  if (new TextEncoder().encode(source).length > 2 << 20) throw Error('Definition exceeds 2 MiB')
  const doc = parseDocument(source, { stringKeys: false, uniqueKeys: true })
  if (doc.errors.length || doc.warnings.length) throw Error('Invalid YAML or JSON')
  visit(doc, (_, n, path) => {
    if (isPair(n) && (!isScalar(n.key) || typeof n.key.value !== 'string')) throw Error('Expected a string key')
    if (path.length > 80 || (n && typeof n === 'object' && ('anchor' in n && n.anchor || 'tag' in n && n.tag))) throw Error('Aliases or tags unsupported')
  })
  return doc.toJS({ maxAliasCount: 0 })
}
const files=(list:{name:string}[]|undefined,message:boolean)=>{
  if(!list?.length)return
  if(!message)throw Error("only a message carries files")
  if(list.length>10||list.some(f=>!f.name.trim()||f.name.length>255||/[\/\\\x00\r\n]/.test(f.name)))throw Error("invalid file name or count")
}
export function parseScenario(system: System, source: string): Scenario {
  const scenario = readDocument(source)
  return parseDefinition(JSON.stringify({...system,scenarios:{...system.scenarios,candidate:scenario}}),true).scenarios!.candidate
}
export function parseSystem(source: string): System {
  return parseDefinition(source,false)
}
function parseDefinition(source: string, inline:boolean):System {
  const value = readDocument(source)
  if (!validate(value)) throw Error(JSON.stringify(validate.errors))
  const check = (set: object | undefined, id: string) => {
    if (!set || !Object.hasOwn(set,id)) throw Error('Unknown reference '+id)
  }
  const agent = (id: string) => check(value.agents,id)
  if(value.policies?.max_agents!=null && Object.keys(value.agents).length>value.policies.max_agents)throw Error("agent count exceeds max_agents")
  const quality = (q: System["quality"]) => {
    if(q?.model) check(value.bindings?.models,q.model)
    if(new TextEncoder().encode(q?.rubric??"").length>4096)throw Error("judge rubric exceeds 4096 bytes")
  }
  quality(value.quality)
  const access=value.evaluation_access
  access?.architects?.forEach(agent)
  access?.app_triggers?.forEach(k=>check(value.capabilities,k))
  for(const evaluation of Object.values(value.evaluations??{})){
    quality(evaluation.quality)
    if(evaluation.quality && (evaluation.mode??"scripted")==="scripted")throw Error("scripted evaluations cannot use a quality judge")
    if(!evaluation.name)throw Error("invalid named evaluation")
    if(new TextEncoder().encode(evaluation.name).length>160)throw Error("evaluation name too long")
    if((evaluation.repetitions??0)>20) throw Error("at most 20 evaluation repetitions")
    const keys=[evaluation.scenarios??"all"].flat()
    if(keys.length>1&&keys.includes("all"))throw Error("select all or specific scenarios")
    if(!evaluation.archived){
      const selected=keys[0]==="all"?Object.keys(value.scenarios??{}):keys
      if(selected.length*(evaluation.repetitions||1)>200)throw Error("at most 200 runs")
      selected.forEach(k=>check(value.scenarios,k))
      if(evaluation.schedule&&evaluation.schedule!=="manual"&&!selected.length)throw Error("scheduled evaluation requires scenarios")
    }
    const maximum=evaluation.thresholds?.maximum_duration
    if(maximum&&duration(maximum)>3600)throw Error("evaluation maximum_duration exceeds one hour")

  }
  const evolution=value.evolution
  if(evolution){
    const changes=["instructions","model","reasoning","communication","create_agent","capabilities","permissions","groups","metadata","mode","proactivity","memory","templates","bindings","interfaces","triggers"]
    for(const k of evolution.allowed_changes??[])if(!changes.includes(k)||evolution.protected?.includes(k))throw Error("unknown or protected change "+k)
    for(const k of evolution.protected??[])if(!changes.includes(k)&&!["credentials","evolution_policy","policies","scenarios","creation"].includes(k))throw Error("unknown protected field "+k)
    const v=evolution.verification
    for(const id of v?.evaluations??[]){
      check(value.evaluations,id)
      if(value.evaluations?.[id]?.archived)throw Error("archived verification evaluation")
    }
    if((v?.repetitions??0)>20)throw Error("at most 20 repetitions")
    if(v?.scenarios&&v.scenarios!=="all")check(value.scenarios,v.scenarios)
    if(evolution.mode==="automatic"&&(!evolution.allowed_changes?.length||!Object.keys(value.scenarios??{}).length))throw Error("automatic evolution requires allowed_changes and scenarios")
  }
  budget(value.policies?.budget)
  for(const t of Object.values(value.triggers??{})){
    agent(t.agent)
    const s=t.schedule
    if(s){
      if(t.capability||t.events?.length||Object.keys(t.match??{}).length)throw Error("use a schedule or events, not both")
      if(!t.message?.trim()||new TextEncoder().encode(t.message).length>8192||new TextEncoder().encode(t.title??"").length>200)throw Error("a schedule needs a message of up to 8192 characters and a title of up to 200")
      if(!/^([01]\d|2[0-3]):[0-5]\d$/.test(s.at))throw Error("set at to a time such as 09:00")
      if(s.timezone)try{
        if(s.timezone==="Local")throw 0
        new Intl.DateTimeFormat("en",{timeZone:s.timezone})
      }catch{throw Error("unknown time zone "+s.timezone)}
      if((s.every==="week")!==Boolean(s.on?.length))throw Error("a weekly schedule, and only that, lists its weekdays in on")
      if(s.every==="month"?!((s.day??0)>=1&&s.day!<=31):s.day)throw Error("a monthly schedule, and only that, has a day from 1 to 31")
      continue
    }
    if(t.message||t.title)throw Error("a message and title belong to a schedule")
    check(value.capabilities,t.capability??"")
    if(!t.events?.length||t.events.length>64)throw Error("list 1 to 64 events")
  }
  Object.values(value.groups ?? {}).forEach(g=>g.agents.forEach(agent))
  Object.values(value.interfaces ?? {}).forEach(i=>agent(i.agent))
  Object.entries(value.bindings?.capabilities ?? {}).forEach(([id,b])=>{
    check(value.capabilities,id)
    if ((b.type === 'connection') !== Boolean(b.service)) throw Error('Invalid service')
  })
  for (const [isTemplate, entries] of [[true,value.templates ?? {}],[false,value.agents]] as const) {
    for(const a of Object.values(entries)){
      if (a.template) {
        if (isTemplate) throw Error('Nested template')
        check(value.templates,a.template)
      } else if(!a.instructions) throw Error('Missing instructions')
      budget(a.budget)
      if(a.model && !/^[a-z][a-z0-9_-]{0,95}$/.test(a.model)) throw Error('Invalid model alias')
      for(const name of Object.keys(a.permissions ?? {})) {
        if (!a.capabilities?.includes(name)) throw Error('Permission requires attached capability '+name)
      }
      a.capabilities?.forEach(id=>check(value.capabilities,id))
      a.creation?.templates?.forEach(id=>check(value.templates,id))
      for(const targets of Object.values(a.communication ?? {})) targets.forEach(agent)
    }
  }
  for(const [key,c] of Object.entries(value.scenarios ?? {})){
    if(c.input.kind==="driver"&&(!inline||key!=="candidate"))throw Error("driver requires inline fixture run")
    const {input,scope,limits} = c
    const inputs=[input,...c.timeline??[]]
    if(inputs.length>64)throw Error("too many inputs")
    for(const [i,input] of inputs.entries()){
    if(input.interface && input.agent) throw Error("select one destination")
    agent((input.interface ? value.interfaces?.[input.interface]?.agent : input.agent) ?? "")
    if(input.after)duration(input.after)
    const kind=input.kind??"message"
    files(input.files,["message","agent_message"].includes(kind))
    if(input.decision&&kind!=="approval"||input.from&&kind!=="agent_message")throw Error("unexpected decision or sender")
    if(["message","failure","agent_message"].includes(kind)&&!input.message?.trim())throw Error("missing message")
    if(input.speed!==undefined&&(kind!=="driver"||input.speed<1||input.speed>1e6))throw Error("invalid speed")
    if(kind==="driver"&&(!input.one_way||!input.agent||!scope?.agents?.includes(input.agent)||!/^[a-z][a-z0-9_-]{0,95}$/.test(input.topic??"")||input.message||input.after||inputs.length!==1||Object.keys(scope.substitutes??{}).length||Object.keys(c.mocks??{}).length||Object.keys(c.fixtures??{}).length||c.script?.length||c.seeds?.length||c.snapshot||c.judge||c.clock||!c.expect.some(a=>a.probe?.kind==="completion")))throw Error("invalid driver input")
    if(kind==="agent_message"){
      agent(input.from??"")
      if(input.from===(input.interface?value.interfaces?.[input.interface]?.agent:input.agent))throw Error("invalid sender")
    }
    if(["integration_event","webhook","app_event"].includes(kind)&&(!input.source?.trim()||!input.topic?.trim()||input.topic.includes("*")))throw Error("missing event")
    if(["api","activation","schedule","approval"].includes(kind)&&!input.topic?.trim())throw Error("missing trigger")
    const timed=kind==="schedule"?value.triggers?.[input.topic!]:undefined
    if(timed&&(!timed.schedule||timed.agent!==(input.interface?value.interfaces?.[input.interface]?.agent:input.agent)||input.message||input.one_way))throw Error("a time trigger goes to its own agent and brings its own message")
    if(kind==="approval"&&(!i||!input.decision))throw Error("invalid approval")
    if(kind==="answer"&&(!i||!input.message?.trim()))throw Error("answer requires a prior question and a message")
    }
    if(!c.expect.length || c.expect.length>100 || (c.script?.length??0)>256 || (c.seeds?.length??0)>100 || Object.keys(c.mocks??{}).length>100) throw Error("invalid scenario size")
    if(scope?.group && (scope.agents?.length || !value.groups?.[scope.group]?.agents.length)) throw Error("invalid group scope")
    scope?.agents?.forEach(agent)
    for(const [id,sub] of Object.entries(scope?.substitutes??{})){agent(id);if(!!sub.replies?.length===!!sub.silent) throw Error("invalid substitute")}
    date(c.clock)
    Object.keys(c.usage??{}).forEach(agent)
    const seconds=limits?.duration?duration(limits.duration):0
    if(input.kind==="driver"?seconds*(input.speed??1)>=2**63/1e9:(limits?.turns??0)>1000||seconds>3600)throw Error("invalid limits")
    for(const [name,m] of Object.entries(c.mocks??{})){
      if(name.startsWith("system_"))throw Error("invalid mock")
      if((m.responses?.length??0)>20)throw Error("at most 20 responses")
      if(m.responses?.length&&(m.returns!=null||m.fail||Object.keys({...m.match,...m.set}).length))throw Error("put returns, fail, match and set inside responses")
      for(const x of m.responses?.length?m.responses:[m]){
        if(x.fail&&Object.keys(x.set??{}).length)throw Error("a failed mock cannot change state")
        if((x.returns!=null)===!!x.fail)throw Error("choose returns or fail")
      }
      if(m.capability) check(value.capabilities,m.capability)
    }
    const ids=new Set(["input"])
    let last=1
    for(const step of c.script??[]){
      const n=step.after_input||1
      if(n<last||n>inputs.length)throw Error("invalid input sequence")
      last=n
      agent(step.agent)
      if(step.id && ids.has(step.id)||step.parent && !ids.has(step.parent))throw Error("invalid interaction reference")
      files(step.files,["send","request","delegate","reply","publish"].includes(step.action))
      if(step.action==="advance")duration(step.duration??"")
      else if(step.action==="tool"||step.action==="approval"){if(!step.tool)throw Error("missing tool")}
      else if(step.action==="wait"||step.action==="cancel"){
        if(!step.parent||!step.message?.trim())throw Error(step.action+" requires a parent and a reason")
        date(step.until)
      }else if(step.action==="progress"){
        if(!step.parent||!step.message?.trim())throw Error("progress requires a parent and a message")
      }else if(step.action==="accept"){
        if(!step.title?.trim())throw Error("accept requires a title")
        date(step.due)
        if(step.id)ids.add(step.id)
      }else{
        date(step.due)
        if(!step.message)throw Error("missing message")
        if(["send","request","delegate"].includes(step.action)&&!(step.action==="request"&&step.to===owner))agent(step.to??"")
        if(step.action==="publish"&&!value.groups?.[step.group??""]?.agents.length)throw Error("missing group")
        if(step.id)ids.add(step.id)
      }
    }
    const probes=new Set<string>()
    for(const a of c.expect){
      if(a.probe){
        if(input.kind!=="driver"||!a.probe.kind||!/^[a-z][a-z0-9_-]{0,95}$/.test(a.probe.id)||probes.has(a.probe.id))throw Error("invalid driver probe")
        const p=a.probe
        if(p.status&&(p.kind!=="http"||p.status<100||p.status>599)||p.at_most&&(p.kind!=="iterations"||p.at_most<1))throw Error("invalid probe constraint")
        if(p.within){if(p.kind!=="duration")throw Error("invalid duration probe");duration(p.within)}
        probes.add(a.probe.id)
      }else if(input.kind==="driver"&&!a.tool_called&&!a.no_tool_called)throw Error("invalid driver check")
      const tool=a.tool_called??a.no_tool_called
      if(input.kind==="driver"&&tool?.agent&&!scope?.agents?.includes(tool.agent))throw Error("tool outside driver scope")
      if(tool&&Object.keys(tool.with??{}).length&&(tool.before||input.kind==="driver"))throw Error("argument checks do not take ordering or fixture runs")
      if(tool?.suffix&&(!tool.tool.trim()||tool.before))throw Error("invalid suffix check")
      if(a.observed){
        const o=a.observed
        if(!o.action||!o.after_input||o.after_input<1||o.after_input>inputs.length)throw Error("invalid observation")
        if(o.tool&&!["tool","approval","failed_tool"].includes(o.action))throw Error("invalid tool filter")
        if(o.agent)agent(o.agent)
        if(o.within)duration(o.within)
      }
      if(Object.keys(a).filter(k=>k!=="critical").length!==1)throw Error("one check per expectation")
      const pair=a.agent_delegated??a.agent_requested??a.message_sent??a.response_received
      if(pair){if(pair.from!==owner)agent(pair.from);if(pair.to&&pair.to!=="@operator"&&pair.to!==owner)agent(pair.to)}
      if(a.work)agent(a.work.owner)
      if(a.budget_reached){agent(a.budget_reached.agent);if(!a.budget_reached.percent)throw Error("budget check requires a percentage")}
      const t=a.tool_called??a.no_tool_called??a.approval_requested
      if(t?.agent)agent(t.agent)
      if(a.no_tool_called?.before)throw Error("no_tool_called does not take before")
      const x=a.state
      if(x?.min_count!=null&&x?.max_count!=null&&x.max_count<x.min_count)throw Error("invalid count range")
      if(x&&x.expected==null&&!x.contains&&x.min_count==null&&x.max_count==null)throw Error("missing state assertion")
    }
  }
  return value
}
/** The project owner as a recipient of requests. Never a sender in input. */
export const owner="@owner"
function budget(b:Budget|undefined){
  if(b&&!b.cost_usd&&!b.tokens)throw Error("a budget needs cost_usd or tokens")
}
function date(value:string|undefined){
  if(value&&(!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value)||!Number.isFinite(Date.parse(value))))throw Error("invalid RFC 3339 time")
}
function duration(value:string){
  const units:Record<string,number>={ns:1e-9,us:1e-6,"µs":1e-6,"μs":1e-6,ms:.001,s:1,m:60,h:3600}
  let total=0
  const rest=value.replace(/^\+/,"").replace(/(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/g,(_,n,u)=>{total+=Number(n)*units[u];return ""})
  if(rest||total<1e-9||total>9223372036)throw Error("invalid duration")
  return total
}
/** Text conditions on one message. Equals and starts_with ignore outer spaces. */
export function matchesText(pair: Pair, message: string): boolean {
  const text=message.trim()
  return message.includes(pair.contains??"")&&(!pair.equals||text===pair.equals.trim())&&
    text.startsWith((pair.starts_with??"").trim())&&(!pair.not_contains||!message.includes(pair.not_contains))
}
export function serializeSystem(system:System): string {
  const text=stringify(system,{aliasDuplicateObjects:false})
  parseSystem(text)
  return text
}

// Apply behavior defaults only. A template never contributes permissions,
// app access, communication relationships or agent creation authority.
export function resolveAgent(system: System, id: string): Agent {
  if (!Object.hasOwn(system.agents, id)) throw Error('Unknown agent ' + id)
  const agent = system.agents[id]
  const result = structuredClone(agent)
  result.name ??= id
  if (agent.template) {
    const template = system.templates?.[agent.template]
    if (!template || !Object.hasOwn(system.templates!, agent.template)) throw Error('Unknown template ' + agent.template)
    for (const key of ['instructions', 'mode', 'proactivity', 'memory', 'model', 'reasoning'] as const) {
      if (result[key] === undefined && template[key] !== undefined) {
        Object.assign(result, { [key]: structuredClone(template[key]) })
      }
    }
  }
  return result
}

export function communicationEnabled(s: System): boolean {
  return Object.keys(s.agents).length > 0
}

export function canInitiate(s: System, from: string, action: string, to: string): boolean {
  if (from === to || !Object.hasOwn(s.agents, from) || !Object.hasOwn(s.agents, to)) return false
  if (action === "publish") action = "send"
  if (action !== "send" && action !== "request" && action !== "delegate") return false
  return s.policies?.communication === "allow" || !!s.agents[from].communication?.[action]?.includes(to)
}
