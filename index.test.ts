import { readdirSync, readFileSync } from 'node:fs'
import { expect, test } from 'bun:test'
import { mayContact, parseLocal, parseQuality, parseRuntime, parseSystem, resolveAgent, serialize } from './index'
import invalid from './testdata/invalid.json'

const file = (name: string) => readFileSync(new URL('./examples/' + name, import.meta.url), 'utf8')
const read = (name: string, text: string) =>
  name.endsWith('.quality.yaml') ? parseQuality(parseSystem(file(name.replace('.quality.', '.system.'))), text)
  : name.endsWith('.local.yaml') ? parseLocal(text) : parseSystem(text)

test('every example is valid and survives writing', () => {
  const names = readdirSync(new URL('./examples', import.meta.url)).filter(n => n.endsWith('.yaml'))
  expect(names.length).toBeGreaterThan(4)
  for (const name of names) {
    const doc = read(name, file(name))
    expect(read(name, serialize(doc))).toEqual(doc)
  }
})
for (const c of invalid) test('refuses ' + c.why, () => {
  const text = file(c.file), changed = text.replace(c.replace, () => c.with)
  expect(changed).not.toBe(text)
  expect(() => read(c.file, changed)).toThrow()
})
test('conformance cases and runtime statements are valid', () => {
  const dir = new URL('./conformance/cases/', import.meta.url)
  for (const n of readdirSync(dir).filter(n => n.endsWith('.system.yaml'))) {
    const t = parseSystem(readFileSync(new URL(n, dir), 'utf8'))
    expect(parseQuality(t, readFileSync(new URL(n.replace('.system.', '.quality.'), dir), 'utf8'))).toBeTruthy()
  }
  const runtimes = new URL('./runtimes/', import.meta.url)
  for (const n of readdirSync(runtimes)) expect(parseRuntime(readFileSync(new URL(n + '/runtime.yaml', runtimes), 'utf8')).name).toBeTruthy()
})
test('templates share behavior, never access', () => {
  const t = parseSystem(file('operations.system.yaml')), desk = resolveAgent(t, 'desk')
  expect(desk.instructions).toContain('customer list')
  expect(desk.skills).toEqual(['tidy'])
  expect(mayContact(t, 'lead', 'delegate', 'desk')).toBe(true)
  expect(mayContact(t, 'desk', 'send', 'lead')).toBe(false)
  expect(mayContact(t, 'desk', 'delegate', '@owner')).toBe(false)
})

test('one-time tasks round-trip without acquiring a recurrence', () => {
  const doc = parseSystem(file('agency.system.yaml'))
  const task = doc.triggers!.daily
  task.schedule = { once: '2027-01-03T09:00:00+01:00' }
  task.due = '2027-01-03T10:00:00Z'
  expect(parseSystem(serialize(doc))).toEqual(doc)
  task.schedule.every = 'week'
  expect(() => parseSystem(serialize(doc))).toThrow()
  task.schedule.at = '09:00'
  expect(() => parseSystem(serialize(doc))).toThrow()
  delete task.schedule.at
  delete task.schedule.every
  task.due = '2027-01-03T08:00:00Z'
  expect(() => parseSystem(serialize(doc))).toThrow()
})
