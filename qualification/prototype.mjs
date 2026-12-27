// Eight simulated panel calls. The imported worker owns native queries,
// consistency checks, binding, projection, watches and invalidation.
import { fstatSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { pathToFileURL } from 'node:url'

const [source, mode] = process.argv.slice(2)
const home = process.env.QUALIFICATION_HOME
if (!home || home !== process.env.HOME || !home.includes('/pm14-')) throw Error('fixture only')
const from = (name) => pathToFileURL(join(source, 'src', name)).href
const { resolveBinding } = await import(from('local.ts'))
const { Python: python, Runtime: runtime } = JSON.parse(readFileSync(join(home, 'observer.json')))
const saved = join(home, 'trust.json')
const store = new Map(mode === 'enroll' ? [] : JSON.parse(readFileSync(saved)))
const send = (item) => console.log(JSON.stringify(item))
const workspaces = Array.from({ length: 6 }, (_, i) => {
  const id = 'w' + i
  return { id, projectId: id, project: id, branch: id, name: id, path: join(home, id),
    hostId: 'local', kind: 'worktree' }
})

async function worker(row, i) {
  // Module isolation keeps each active workspace's own unsubscribe handle.
  const { default: activate, deactivate } = await import(from('worker.ts') + '?fixture=' + i)
  const context = { workspaceId: row.id, branch: row.branch }
  let request, onChange, busy = false, again = false
  const api = {
    host: { has: () => true, call: async (name) => {
      if (name === 'workspace.readContext') return context
      if (name === 'workspace.list') return { workspaces, truncated: false }
      throw Error('unexpected host call')
    } },
    events: { on: (_, cb) => { onChange = cb } },
    settings: { get: () => ({ python, runtime }), onDidChange() {} },
    storage: { get: key => store.get(key) },
    panels: {
      handle: (_, cb) => { request = cb },
      post: () => refresh(),
    },
  }
  if (mode === 'enroll') {
    const b = await resolveBinding(api, new AbortController().signal)
    store.set(b.key, b.token)
    return
  }
  activate(api)
  onChange({ context })
  async function refresh() {
    if (busy) { again = true; return }
    busy = true
    do {
      again = false
      await Promise.all(Array.from({ length: i ? 1 : 3 }, async (_, n) => {
        const r = await request({ action: 'refresh' }, { signal: new AbortController().signal })
        if (r.kind !== 'plan' || r.project !== row.id || r.branch !== row.branch || !r.live)
          throw Error('inconsistent prototype result: ' + r.kind + ' ' + r.issue)
        send({ view: i, reader: n, blocked: r.blocked, graph: r.graph })
      }))
    } while (again)
    busy = false
  }
  refresh()
  return deactivate
}

const workers = await Promise.all(workspaces.map(worker))
if (mode === 'enroll') {
  writeFileSync(saved, JSON.stringify([...store]), { mode: 0o600 })
} else {
  send({ ready: true })
  const input = createInterface({ input: process.stdin })
  for await (const cmd of input) {
    if (cmd !== 'stats') throw Error('unexpected control')
    const { user, system } = process.cpuUsage()
    const fds = readdirSync(process.platform === 'darwin' ? '/dev/fd' : '/proc/self/fd')
      .filter(name => { try { fstatSync(Number(name)); return true } catch { return false } })
    send({ cpu_us: user + system, fds: fds.length, heap_bytes: process.memoryUsage().heapUsed, goroutines: null })
  }
  for (const stop of workers) stop()
}
