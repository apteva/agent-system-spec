import Ajv, { type ValidateFunction } from 'ajv'
import { isPair, isScalar, parseDocument, stringify, visit } from 'yaml'
import localSchema from './schema/local.schema.json'
import qualitySchema from './schema/quality.schema.json'
import runtimeSchema from './schema/runtime.schema.json'
import systemSchema from './schema/system.schema.json'
import type { Agent, Answer, Check, Local, Parameter, Quality, Runtime, Scenario, System } from './types'
export * from './types'

const ajv = new Ajv({ ownProperties: true, strict: false })
const isSystem = ajv.compile<System>(systemSchema)
const isLocal = ajv.compile<Local>(localSchema)
const isQuality = ajv.compile<Quality>(qualitySchema)
const isRuntime = ajv.compile<Runtime>(runtimeSchema)

export const owner = '@owner'

function read<T>(source: string, valid: ValidateFunction<T>): T {
  if (new TextEncoder().encode(source).length > 2 << 20) throw Error('the document exceeds 2 MiB')
  const doc = parseDocument(source, { stringKeys: false, uniqueKeys: true })
  if (doc.errors.length || doc.warnings.length) throw Error('not valid YAML or JSON')
  visit(doc, (_, node, path) => {
    if (isPair(node) && (!isScalar(node.key) || typeof node.key.value !== 'string')) throw Error('a key must be text')
    if (path.length > 80 || (node && typeof node === 'object' && (('anchor' in node && node.anchor) || ('tag' in node && node.tag)))) throw Error('aliases, tags and more than 40 levels are not allowed')
  })
  const value: unknown = doc.toJS({ maxAliasCount: 0 })
  if (!valid(value)) throw Error((valid.errors ?? []).map(e => `${e.instancePath} ${e.message}`).join('\n'))
  return value
}
const need = (set: object | undefined, key: string, what: string) => {
  if (!set || !Object.hasOwn(set, key)) throw Error(`unknown ${what} ${JSON.stringify(key)}`)
}
const fail = (bad: unknown, message: string) => { if (bad) throw Error(message) }

const placeholder = /\\?\{\{([^{}]*)\}\}/g
function fits(p: Parameter, v: unknown) {
  if (p.type === 'string' || p.type === 'boolean') return typeof v === p.type
  return typeof v === 'number' && Number.isFinite(v) && (p.type === 'number' || Number.isInteger(v))
}
function accepts(p: Parameter, v: unknown) {
  return fits(p, v) && (!p.options?.length || p.options.some(o => String(o) === String(v)))
}
function schema(s: Record<string, unknown> | undefined, object: boolean) {
  if (!s) return
  const kind = s.type as string
  const own: Record<string, string[]> = {
    object: ['properties', 'required', 'additionalProperties'], array: ['items', 'minItems', 'maxItems'], string: ['minLength', 'maxLength'],
    number: ['minimum', 'maximum'], integer: ['minimum', 'maximum'], boolean: [],
  }
  fail(typeof kind !== 'string' || !Object.hasOwn(own, kind) || (object && kind !== 'object'), 'a schema needs one type')
  const child = (v: unknown) => {
    fail(!v || typeof v !== 'object' || Array.isArray(v), 'expected a schema')
    schema(v as Record<string, unknown>, false)
  }
  for (const [k, v] of Object.entries(s)) {
    fail(!['type', 'description', 'enum', ...own[kind]].includes(k), `${k} cannot be used for ${kind}`)
    fail(k === 'description' && typeof v !== 'string', 'description must be text')
    fail(k === 'enum' && (!Array.isArray(v) || !v.length), 'enum must list values')
    fail(k === 'additionalProperties' && typeof v !== 'boolean', 'additionalProperties must be true or false')
    fail(['minimum', 'maximum'].includes(k) && typeof v !== 'number', `${k} must be a number`)
    fail(/^(min|max)(Items|Length)$/.test(k) && !(Number.isInteger(v) && (v as number) >= 0), `${k} must be a number`)
    if (k === 'items') child(v)
    if (k === 'properties') {
      fail(!v || typeof v !== 'object' || Array.isArray(v), 'properties must hold schemas')
      Object.values(v as object).forEach(child)
    }
    if (k === 'required') {
      fail(!Array.isArray(v), 'required must be a list')
      ;(v as unknown[]).forEach(x => need(s.properties as object, String(x), 'field'))
    }
  }
}

const mostAgents = 1000

/** The addresses of a system: agents, groups, single agents of a group and people. */
export function knows(sys: System, address: string): boolean {
  if (address.startsWith('@')) return address === owner || Object.hasOwn(sys.people ?? {}, address.slice(1))
  if (Object.hasOwn(sys.agents, address)) return true
  const [, group, n] = /^(.+)-([1-9][0-9]*)$/.exec(address) ?? []
  return group !== undefined && Object.hasOwn(sys.agents, group) && Number(n) <= (sys.agents[group].count ?? 0)
}
const isGroup = (sys: System, k: string) => Object.hasOwn(sys.agents, k) && sys.agents[k].count !== undefined

function validInstant(value: string) {
  const match = /^(\d{4})-(\d{2})-(\d{2})T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(value)
  return !!match && Number.isFinite(Date.parse(value)) && Number(match[3]) <= new Date(Date.UTC(+match[1], +match[2], 0)).getUTCDate()
}

export function parseSystem(source: string): System {
  const sys = read(source, isSystem)
  const agent = (k: string) => fail(k.startsWith('@') || !knows(sys, k), 'unknown agent ' + k)
  const text = (...list: (string | undefined)[]) => {
    for (const s of list) for (const m of (s ?? '').matchAll(placeholder)) if (!m[0].startsWith('\\')) need(sys.parameters, m[1], 'parameter')
  }
  const budget = (b: System['budget']) => fail(b && !b.cost_usd && !b.tokens, 'a budget needs cost_usd or tokens')
  const skills = (list?: string[]) => list?.forEach(k => need(sys.skills, k, 'skill'))
  const count = Object.values(sys.agents).reduce((n, a) => n + (a.count ?? 1), 0)
  fail(!Object.keys(sys.agents).length, 'a system needs at least one agent')
  fail(Object.hasOwn(sys.people ?? {}, 'owner'), 'the owner is always there and needs no entry')
  fail(sys.limits?.agents && count > sys.limits.agents, 'limits.agents: the system already has more agents')
  if (sys.entry) { need(sys.agents, sys.entry, 'agent'); fail(isGroup(sys, sys.entry), 'entry must be one single agent') }
  budget(sys.budget)
  sys.required_extensions?.forEach(k => fail(!/^[a-z][a-z0-9-]*([.][a-z0-9-]+)+$/.test(k), 'invalid extension name'))
  for (const [k, p] of Object.entries(sys.parameters ?? {})) {
    fail(p.options?.some(o => !fits(p, o)) || (p.default != null && !accepts(p, p.default)), `parameters.${k}: wrong value`)
  }
  for (const c of Object.values(sys.capabilities ?? {})) {
    for (const x of Object.values(c.tools ?? {})) { schema(x.input, true); schema(x.output, false) }
    for (const x of Object.values(c.events ?? {})) schema(x.payload, true)
  }
  for (const x of Object.values(sys.skills ?? {})) {
    const web = x.source.startsWith('https://')
    fail(web ? /^https:\/\/$|[@ ]/.test(x.source) : /^\/|[\\:]/.test(x.source) || x.source.split('/').includes('..'), 'use a path inside the folder or an https address')
  }
  for (const p of Object.values(sys.templates ?? {})) { skills(p.skills); schema(p.result, true); text(p.instructions) }
  for (const [name, a] of Object.entries(sys.agents)) {
    fail(isGroup(sys, /^(.+)-[1-9][0-9]*$/.exec(name)?.[1] ?? ''), `the name ${name} belongs to a group`)
    fail((a.count ?? 0) > mostAgents, 'count: too many agents')
    if (a.template) need(sys.templates, a.template, 'template')
    else fail(!a.instructions, 'an agent needs instructions or a template')
    a.capabilities?.forEach(k => need(sys.capabilities, k, 'capability'))
    for (const [k, p] of Object.entries(a.permissions ?? {})) {
      fail(!a.capabilities?.includes(k), `the agent does not have the capability ${k}`)
      const names = [...p.allow ?? [], ...p.ask ?? [], ...p.deny ?? []]
      names.forEach(n => need(sys.capabilities?.[k].tools, n, 'tool'))
      fail(new Set(names).size !== names.length, 'a tool has two rules')
      fail(p.approver && !knows(sys, p.approver), 'unknown person ' + p.approver)
    }
    Object.values(a.communication ?? {}).flat().forEach(k => fail(k === owner || !knows(sys, k), 'unknown address ' + k))
    fail(a.communication?.delegate?.some(k => k.startsWith('@')), 'ask people instead of delegating to them')
    if (a.creation) {
      fail(a.creation.max < 1 || (!a.creation.agents?.length && !a.creation.any_instructions), 'creation needs max and agents or any_instructions')
      a.creation.agents?.forEach(k => fail(!isGroup(sys, k), k + ' is no agent with a count'))
    }
    skills(a.skills); budget(a.budget); schema(a.result, true); text(a.instructions, a.description)
  }
  const bytes = (s?: string) => new TextEncoder().encode(s ?? '').length
  for (const x of Object.values(sys.triggers ?? {})) {
    agent(x.agent)
    fail(!x.schedule === !x.event, 'set either schedule or event')
    fail(bytes(x.message) > 8192 || bytes(x.title) > 200, 'the message or title is too long')
    text(x.message, x.title)
    if (x.due) {
      fail(!x.schedule?.once || !x.title?.trim(), 'a deadline requires a titled one-time trigger')
      fail(!validInstant(x.due) || Math.floor(Date.parse(x.due)/1000) <= Date.parse(x.schedule!.once!)/1000, 'deadline must follow the scheduled start')
    }
    if (x.event) {
      need(sys.capabilities, x.event.capability, 'capability')
      fail(!x.event.names.length, 'name at least one event')
      x.event.names.forEach(n => {
        const events = sys.capabilities?.[x.event!.capability].events
        need(events, n, 'event')
        if (!x.conversation) return
        const fields = events![n].payload?.properties as Record<string, { type?: string }> | undefined
        fail(!fields || !Object.hasOwn(fields, x.conversation) || !['string', 'integer'].includes(fields[x.conversation].type ?? ''), `the event ${n} has no field ${x.conversation} for the conversation`)
      })
      continue
    }
    const s = x.schedule!
    fail(!x.message, 'a schedule needs a message')
    fail(x.conversation, 'only an event has a conversation')
    if (s.once) {
      fail(s.every || s.at || s.timezone || s.on?.length || s.day, 'choose once or a repeating schedule')
      fail(!validInstant(s.once) || Date.parse(s.once) <= 0 || Date.parse(s.once)%1000, 'invalid one-time start')
      continue
    }
    fail(!s.every, 'choose once or every')
    if (/^\d+m$/.test(s.every!)) fail(s.at || s.timezone, 'a schedule in minutes has no at and no timezone')
    else fail(!/^([01]\d|2[0-3]):[0-5]\d$/.test(s.at ?? ''), 'set at to a time such as 09:00')
    if (s.timezone) try {
      if (s.timezone === 'Local') throw 0
      new Intl.DateTimeFormat('en', { timeZone: s.timezone })
    } catch { throw Error('unknown time zone ' + s.timezone) }
    fail((s.every === 'week') !== Boolean(s.on?.length), 'a weekly schedule, and only that, lists its weekdays in on')
    fail(s.every === 'month' ? !(s.day && s.day <= 31) : s.day, 'a monthly schedule, and only that, has a day from 1 to 31')
  }
  return sys
}

/** One agent with the behavior of its template filled in. */
export function resolveAgent(sys: System, key: string): Agent {
  need(sys.agents, key, 'agent')
  const a = structuredClone(sys.agents[key])
  const p = a.template ? sys.templates?.[a.template] : undefined
  a.name ??= key
  if (p) {
    for (const k of ['description', 'instructions', 'model', 'effort', 'skills', 'result'] as const) {
      if (a[k] === undefined && p[k] !== undefined) Object.assign(a, { [k]: structuredClone(p[k]) })
    }
    if (p.extensions) a.extensions = { ...structuredClone(p.extensions), ...a.extensions }
  }
  return a
}

export function mayContact(sys: System, from: string, action: 'send' | 'request' | 'delegate', to: string): boolean {
  if (from === to || !Object.hasOwn(sys.agents, from)) return false
  if (to === owner) return action !== 'delegate'
  if (to.startsWith('@') && action === 'delegate') return false
  const group = /^(.+)-[1-9][0-9]*$/.exec(to)?.[1] ?? ''
  return knows(sys, to) && !!sys.agents[from].communication?.[action]?.some(k => k === to || (k === group && isGroup(sys, k)))
}

export function parseLocal(source: string): Local {
  const l = read(source, isLocal)
  for (const b of Object.values(l.capabilities ?? {})) {
    fail(!b.mcp === !b.native, 'set either mcp or native')
    fail(b.mcp && !b.mcp.url === !b.mcp.command, 'an MCP server has either a url or a command')
  }
  l.accept?.forEach(feature)
  return l
}

export const features = ['send', 'request', 'delegate', 'contact_rules', 'offline_delivery', 'owner_messages', 'loop_limit', 'tools', 'tool_deny', 'tool_ask',
  'work_status', 'results', 'schedules', 'events', 'budget_tokens', 'budget_cost', 'models', 'effort', 'skills',
  'conversations', 'urgent', 'expires', 'people', 'count', 'creation']
const feature = (k: string) => fail(!features.includes(k), 'unknown feature ' + k)

export function parseRuntime(source: string): Runtime {
  const r = read(source, isRuntime)
  for (const [k, s] of Object.entries(r.features)) { feature(k); fail(s.level !== 'exact' && !s.note, k + ': say what differs') }
  return r
}

export function parseQuality(sys: System, source: string): Quality {
  const q = read(source, isQuality)
  Object.values(q.scenarios).forEach(s => scenario(sys, s))
  for (const e of Object.values(q.evaluations ?? {})) {
    e.scenarios?.forEach(k => need(q.scenarios, k, 'scenario'))
    fail((e.repetitions ?? 0) > 20, 'at most 20 repetitions')
    fail(e.judge && e.mode !== 'model', 'a judge needs model runs')
  }
  const c = q.changes
  c?.allowed?.forEach(k => fail(c.protected?.includes(k), k + ' is both allowed and protected'))
  c?.require?.forEach(k => need(q.evaluations, k, 'evaluation'))
  fail(c?.mode === 'automatic' && (!c.allowed?.length || !c.require?.length), 'automatic needs allowed and require')
  return q
}

function scenario(sys: System, s: Scenario) {
  const added = new Set(s.script?.flatMap(l => l.do.flatMap(a => a.add ? [a.add.name] : [])))
  const agent = (k: string) => fail(!added.has(k) && (k.startsWith('@') || !knows(sys, k)), 'unknown agent ' + k)
  const single = (k: string) => { fail(isGroup(sys, k), `${k} is a group. Name one of its agents, such as ${k}-1`); agent(k) }
  const tool = (c: string, k: string) => { need(sys.capabilities, c, 'capability'); need(sys.capabilities![c].tools, k, 'tool') }
  const anyTool = (k: string) => fail(!Object.values(sys.capabilities ?? {}).some(c => c.tools && Object.hasOwn(c.tools, k)), 'unknown tool ' + k)
  const one = (x: object, what: string) => fail(Object.keys(x).length !== 1, `${what} has exactly one field`)
  const check = (c: Check) => {
    one(c, 'a check')
    for (const x of [c.received, c.not_received, c.answered, c.asked, c.not_asked]) {
      const spoken = x === c.asked || x === c.answered || x === c.not_asked
      fail((x?.after || x?.times) && x !== c.received, 'after and times belong to received')
      fail(x && !spoken && (x.person || x.conversation), 'person and conversation belong to asked and answered')
      fail(x?.person && !knows(sys, x.person), 'unknown person ' + x?.person)
      if (x && (x.agent || !spoken)) agent(x.agent ?? '')
    }
    for (const x of [c.together, c.not_together]) if (x) { fail(x.texts.length < 2, 'name at least two texts'); agent(x.agent) }
    if (c.work) agent(c.work.agent)
    for (const x of [c.called, c.not_called]) if (x) { tool(x.capability, x.tool); if (x.before) tool(x.capability, x.before) }
    if (c.held) anyTool(c.held)
  }
  fail(!s.steps.length || !s.expect.length, 'needs steps and expect')
  fail(s.within && !/^(\d+(ms|s|m|h))+$/.test(s.within), 'within must be a time such as 90s')
  for (const x of s.steps) {
    const { as, refused, in: place, ...field } = x
    fail(place && !x.approve && !x.reject, 'in belongs to approve and reject')
    one(field, 'a step')
    fail((as || refused) && !x.answer && !x.approve && !x.reject, 'as and refused belong to answer, approve and reject')
    fail(as && !knows(sys, as), 'unknown person ' + as)
    if (x.send) single(x.send.to)
    if (x.answer) single(x.answer.to)
    if (x.stop ?? x.start) single((x.stop ?? x.start)!)
    if (x.approve ?? x.reject) anyTool((x.approve ?? x.reject)!)
    if (x.remove) single(x.remove)
    if (x.trigger) need(sys.triggers, x.trigger, 'trigger')
    if (x.miss) { need(sys.triggers, x.miss, 'schedule'); fail(!sys.triggers![x.miss].schedule, x.miss + ' has no schedule') }
    if (x.event) { need(sys.capabilities, x.event.capability, 'capability'); need(sys.capabilities![x.event.capability].events, x.event.name, 'event') }
    if (x.await) { check(x.await); fail(x.await.not_called || x.await.not_received || x.await.not_together || x.await.not_asked, 'await something that happens') }
  }
  for (const [c, tools] of Object.entries(s.tools ?? {})) for (const [k, answers] of Object.entries(tools)) {
    tool(c, k)
    answers.forEach((a: Answer) => {
      const n = [a.returns != null, a.fails, a.from].filter(Boolean).length
      fail(a.takes && !/^(\d+(ms|s|m))+$/.test(a.takes), 'takes must be a time such as 5s')
      fail(n > 1 || !n && !a.takes, 'set one of returns, fails and from')
      for (const other of [a.after, a.from]) if (other) tool(c, other)
      const output = sys.capabilities![c].tools![k].output
      fail(a.returns != null && output && !ajv.validate(output, a.returns), 'the answer does not fit the output of the tool')
    })
  }
  for (const line of s.script ?? []) {
    agent(line.agent)
    fail(!line.do.length, 'a line needs do')
    for (const a of line.do) {
      one(a, 'an action')
      if (a.call) tool(a.call.capability, a.call.tool)
      if (a.as_owner) agent(a.as_owner.to)
      const x = a.send ?? a.request ?? a.delegate
      fail(x && !added.has(x.to) && !knows(sys, x.to), 'unknown address ' + x?.to)
    }
  }
  s.expect.forEach(check)
}

export const serialize = (doc: System | Local | Quality | Runtime) => stringify(doc, { aliasDuplicateObjects: false })
