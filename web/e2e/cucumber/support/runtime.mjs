// Real API + worker fixture for Cucumber acceptance tests. Builds both
// binaries once, applies the SQLite migrations, starts a dev-mode API
// and a self-registering worker, and exposes a small HTTP client.
import { execFileSync, spawn } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createServer as tcpServer } from 'node:net'
import { randomBytes } from 'node:crypto'
import { fileURLToPath } from 'node:url'

const repo = fileURLToPath(new URL('../../../../', import.meta.url))
const server = join(repo, 'server')

let runtime

async function freePort() {
  const listener = tcpServer()
  await new Promise((resolve) => listener.listen(0, '127.0.0.1', resolve))
  const address = listener.address()
  if (!address || typeof address === 'string') throw new Error('no port')
  await new Promise((resolve, reject) => listener.close((err) => (err ? reject(err) : resolve())))
  return address.port
}

export async function startRuntime() {
  const dir = await mkdtemp(join(tmpdir(), 'calcside-cucumber-'))
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => !key.startsWith('CALCSIDE_') && !key.startsWith('ATLAS_')),
  )
  const apiBin = join(dir, 'calcside')
  const workerBin = join(dir, 'calcside-worker')
  const db = join(dir, 'cucumber.db')
  const key = randomBytes(32).toString('hex')

  execFileSync('go', ['build', '-o', apiBin, './cmd/calcside'], { cwd: server, env, stdio: 'pipe' })
  execFileSync('go', ['build', '-o', workerBin, './cmd/calcside-worker'], { cwd: server, env, stdio: 'pipe' })
  execFileSync('atlas', ['migrate', 'apply', '--env', 'sqlite'], {
    cwd: server,
    env: { ...env, ATLAS_DB_URL: `sqlite://${db}` },
    stdio: 'pipe',
  })

  const apiPort = await freePort()
  const internalPort = await freePort()
  const workerPort = await freePort()
  const apiURL = `http://127.0.0.1:${apiPort}`
  const internalURL = `http://127.0.0.1:${internalPort}`
  const workerAddr = `127.0.0.1:${workerPort}`

  let log = ''
  const children = new Set()
  const start = (bin, args, tag) => {
    const child = spawn(bin, args, { cwd: repo, env, stdio: 'pipe' })
    children.add(child)
    child.on('exit', () => children.delete(child))
    for (const stream of [child.stdout, child.stderr]) {
      stream?.on('data', (chunk) => {
        log = (log + `[${tag}] ` + String(chunk)).slice(-64_000)
      })
    }
    return child
  }
  const stop = (child) =>
    new Promise((resolve) => {
      if (!child || child.exitCode !== null || child.signalCode !== null) return resolve()
      const timer = setTimeout(() => {
        try {
          child.kill('SIGKILL')
        } catch {}
      }, 4000)
      child.on('exit', () => {
        clearTimeout(timer)
        resolve()
      })
      try {
        child.kill('SIGTERM')
      } catch {}
    })

  const api = start(
    apiBin,
    [
      'serve',
      '--dev',
      '--store',
      'sqlite',
      '--dsn',
      db,
      '--addr',
      `127.0.0.1:${apiPort}`,
      '--internal-addr',
      `127.0.0.1:${internalPort}`,
      '--console-origin',
      apiURL,
      '--max-instances-per-user',
      '100',
      '--worker-key',
      key,
    ],
    'api',
  )
  const worker = start(
    workerBin,
    [
      'serve',
      '--listen',
      workerAddr,
      '--api-addr',
      internalURL,
      '--shared-key',
      key,
      '--node-id',
      'w1',
      '--advertise-addr',
      workerAddr,
      '--instance-memory-max',
      '0',
    ],
    'worker',
  )

  const wait200 = async (url, label, ms = 60_000) => {
    const started = Date.now()
    for (;;) {
      try {
        const res = await fetch(url, { signal: AbortSignal.timeout(1000) })
        if (res.status === 200) return
      } catch {}
      if (api.exitCode !== null) throw new Error(`api exited: ${log}`)
      if (worker.exitCode !== null) throw new Error(`worker exited: ${log}`)
      if (Date.now() - started > ms) throw new Error(`${label} timeout: ${log}`)
      await new Promise((resolve) => setTimeout(resolve, 200))
    }
  }
  await wait200(`${apiURL}/healthz`, 'api')
  await wait200(`http://${workerAddr}/readyz`, 'worker')

  runtime = {
    apiURL,
    async request(method, path, opts = {}) {
      const headers = { 'X-Requested-With': 'calcside', ...(opts.headers ?? {}) }
      if (opts.token) headers.Authorization = `Bearer ${opts.token}`
      let body = opts.body
      if (body !== undefined && typeof body !== 'string' && !Buffer.isBuffer(body)) {
        headers['Content-Type'] = 'application/json'
        body = JSON.stringify(body)
      }
      const res = await fetch(apiURL + path, { method, headers, body, signal: AbortSignal.timeout(30_000) })
      const text = await res.text()
      let json
      try {
        json = JSON.parse(text)
      } catch {}
      return { status: res.status, json, text, headers: res.headers }
    },
    async close() {
      await Promise.all([...children].map(stop))
      await rm(dir, { recursive: true, force: true })
    },
    logs: () => log,
  }
  return runtime
}

export function getRuntime() {
  if (!runtime) throw new Error('runtime not started')
  return runtime
}

export async function stopRuntime() {
  await runtime?.close()
  runtime = undefined
}
