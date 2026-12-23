import Ajv, { type ValidateFunction } from 'ajv'
import { isPair, isScalar, parseDocument, stringify, visit } from 'yaml'
import localSchema from './schema/local.schema.json'
import qualitySchema from './schema/quality.schema.json'
import runtimeSchema from './schema/runtime.schema.json'
import teamSchema from './schema/team.schema.json'
import type { Agent, Answer, Check, Local, Parameter, Quality, Runtime, Scenario, Team } from './types'
export * from './types'

const ajv = new Ajv({ ownProperties: true, strict: false })
const isTeam = ajv.compile<Team>(teamSchema)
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

export function parseTeam(source: string): Team {
  const t = read(source, isTeam)
  const agent = (k: string) => need(t.agents, k, 'agent')
  const text = (...list: (string | undefined)[]) => {
    for (const s of list) for (const m of (s ?? '').matchAll(placeholder)) if (!m[0].startsWith('\\')) need(t.parameters, m[1], 'parameter')
  }
  const budget = (b: Team['budget']) => fail(b && !b.cost_usd && !b.tokens, 'a budget needs cost_usd or tokens')
  const skills = (list?: string[]) => list?.forEach(k => need(t.skills, k, 'skill'))
  const count = Object.keys(t.agents).length
  fail(!count, 'a team needs at least one agent')
  fail(t.limits?.agents && count > t.limits.agents, 'limits.agents: the team already has more agents')
  if (t.entry) agent(t.entry)
  budget(t.budget)
  t.required_extensions?.forEach(k => fail(!/^[a-z][a-z0-9-]*([.][a-z0-9-]+)+$/.test(k), 'invalid extension name'))
  for (const [k, p] of Object.entries(t.parameters ?? {})) {
    fail(p.options?.some(o => !fits(p, o)) || (p.default != null && !accepts(p, p.default)), `parameters.${k}: wrong value`)
  }
  for (const c of Object.values(t.capabilities ?? {})) {
    for (const x of Object.values(c.tools ?? {})) { schema(x.input, true); schema(x.output, false) }
    for (const x of Object.values(c.events ?? {})) schema(x.payload, true)
  }
  for (const x of Object.values(t.skills ?? {})) {
    const web = x.source.startsWith('https://')
    fail(web ? /^https:\/\/$|[@ ]/.test(x.source) : /^\/|[\\:]/.test(x.source) || x.source.split('/').includes('..'), 'use a path inside the folder or an https address')
  }
  for (const p of Object.values(t.templates ?? {})) { skills(p.skills); schema(p.result, true); text(p.instructions) }
  for (const a of Object.values(t.agents)) {
    if (a.template) need(t.templates, a.template, 'template')
    else fail(!a.instructions, 'an agent needs instructions or a template')
    a.capabilities?.forEach(k => need(t.capabilities, k, 'capability'))
    for (const [k, p] of Object.entries(a.permissions ?? {})) {
      fail(!a.capabilities?.includes(k), `the agent does not have the capability ${k}`)
      const names = [...p.allow ?? [], ...p.ask ?? [], ...p.deny ?? []]
      names.forEach(n => need(t.capabilities?.[k].tools, n, 'tool'))
      fail(new Set(names).size !== names.length, 'a tool has two rules')
    }
    Object.values(a.communication ?? {}).flat().forEach(agent)
    if (a.creation) {
      fail(a.creation.max < 1 || (!a.creation.templates?.length && !a.creation.any_instructions), 'creation needs max and templates or any_instructions')
      a.creation.templates?.forEach(k => need(t.templates, k, 'template'))
    }
    skills(a.skills); budget(a.budget); schema(a.result, true); text(a.instructions, a.description)
  }
  const bytes = (s?: string) => new TextEncoder().encode(s ?? '').length
  for (const x of Object.values(t.triggers ?? {})) {
    agent(x.agent)
    fail(!x.schedule === !x.event, 'set either schedule or event')
    fail(bytes(x.message) > 8192 || bytes(x.title) > 200, 'the message or title is too long')
    text(x.message, x.title)
    if (x.event) {
      need(t.capabilities, x.event.capability, 'capability')
      fail(!x.event.names.length, 'name at least one event')
      x.event.names.forEach(n => need(t.capabilities?.[x.event!.capability].events, n, 'event'))
      continue
    }
    const s = x.schedule!
    fail(!x.message, 'a schedule needs a message')
    fail(!/^([01]\d|2[0-3]):[0-5]\d$/.test(s.at), 'set at to a time such as 09:00')
    if (s.timezone) try {
      if (s.timezone === 'Local') throw 0
      new Intl.DateTimeFormat('en', { timeZone: s.timezone })
    } catch { throw Error('unknown time zone ' + s.timezone) }
    fail((s.every === 'week') !== Boolean(s.on?.length), 'a weekly schedule, and only that, lists its weekdays in on')
    fail(s.every === 'month' ? !(s.day && s.day <= 31) : s.day, 'a monthly schedule, and only that, has a day from 1 to 31')
  }
  return t
}

/** One agent with the behavior of its template filled in. */
export function resolveAgent(t: Team, key: string): Agent {
  need(t.agents, key, 'agent')
  const a = structuredClone(t.agents[key])
  const p = a.template ? t.templates?.[a.template] : undefined
  a.name ??= key
  if (p) {
    for (const k of ['description', 'instructions', 'model', 'effort', 'skills', 'result'] as const) {
      if (a[k] === undefined && p[k] !== undefined) Object.assign(a, { [k]: structuredClone(p[k]) })
    }
    if (p.extensions) a.extensions = { ...structuredClone(p.extensions), ...a.extensions }
  }
  return a
}

export function mayContact(t: Team, from: string, action: 'send' | 'request' | 'delegate', to: string): boolean {
  if (from === to || !Object.hasOwn(t.agents, from)) return false
  if (to === owner) return action !== 'delegate'
  return Object.hasOwn(t.agents, to) && !!t.agents[from].communication?.[action]?.includes(to)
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
  'work_status', 'results', 'schedules', 'events', 'budget_tokens', 'budget_cost', 'models', 'effort', 'skills', 'creation']
const feature = (k: string) => fail(!features.includes(k), 'unknown feature ' + k)

export function parseRuntime(source: string): Runtime {
  const r = read(source, isRuntime)
  for (const [k, s] of Object.entries(r.features)) { feature(k); fail(s.level !== 'exact' && !s.note, k + ': say what differs') }
  return r
}

export function parseQuality(t: Team, source: string): Quality {
  const q = read(source, isQuality)
  Object.values(q.scenarios).forEach(s => scenario(t, s))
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

function scenario(t: Team, s: Scenario) {
  const agent = (k: string) => need(t.agents, k, 'agent')
  const tool = (c: string, k: string) => { need(t.capabilities, c, 'capability'); need(t.capabilities![c].tools, k, 'tool') }
  const anyTool = (k: string) => fail(!Object.values(t.capabilities ?? {}).some(c => c.tools && Object.hasOwn(c.tools, k)), 'unknown tool ' + k)
  const one = (x: object, what: string) => fail(Object.keys(x).length !== 1, `${what} has exactly one field`)
  const check = (c: Check) => {
    one(c, 'a check')
    for (const x of [c.received, c.not_received, c.answered, c.asked, c.work]) if (x) agent(x.agent)
    for (const x of [c.called, c.not_called]) if (x) tool(x.capability, x.tool)
    if (c.held) anyTool(c.held)
  }
  fail(!s.steps.length || !s.expect.length, 'needs steps and expect')
  fail(s.within && !/^(\d+(ms|s|m|h))+$/.test(s.within), 'within must be a time such as 90s')
  for (const x of s.steps) {
    one(x, 'a step')
    if (x.send) agent(x.send.to)
    if (x.answer) agent(x.answer.to)
    if (x.stop ?? x.start) agent((x.stop ?? x.start)!)
    if (x.approve ?? x.reject) anyTool((x.approve ?? x.reject)!)
    if (x.trigger) need(t.triggers, x.trigger, 'trigger')
    if (x.event) { need(t.capabilities, x.event.capability, 'capability'); need(t.capabilities![x.event.capability].events, x.event.name, 'event') }
    if (x.await) { check(x.await); fail(x.await.not_called || x.await.not_received, 'await something that happens') }
  }
  for (const [c, tools] of Object.entries(s.tools ?? {})) for (const [k, answers] of Object.entries(tools)) {
    tool(c, k)
    answers.forEach((a: Answer) => {
      fail((a.returns != null) === !!a.fails, 'set either returns or fails')
      const output = t.capabilities![c].tools![k].output
      fail(a.returns != null && output && !ajv.validate(output, a.returns), 'the answer does not fit the output of the tool')
    })
  }
  for (const line of s.script ?? []) {
    agent(line.agent)
    fail(!line.do.length, 'a line needs do')
    for (const a of line.do) {
      one(a, 'an action')
      if (a.call) tool(a.call.capability, a.call.tool)
      const x = a.send ?? a.request ?? a.delegate
      if (x && x.to !== owner) agent(x.to)
    }
  }
  s.expect.forEach(check)
}

export const serialize = (doc: Team | Local | Quality | Runtime) => stringify(doc, { aliasDuplicateObjects: false })
