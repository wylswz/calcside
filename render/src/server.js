import http from 'node:http';
import { createHash, timingSafeEqual } from 'node:crypto';
import { pathToFileURL } from 'node:url';

import {
  ClosedError,
  QueueFullError,
  RenderJobError,
  RenderPool,
  TimeoutError,
  WorkerDiedError,
} from './pool.js';

const BODY_LIMIT = 1536 * 1024; // 1.5 MiB

class HttpError extends Error {
  constructor(status, msg) {
    super(msg);
    this.status = status;
  }
}

function authorized(req, keyHash) {
  const h = req.headers.authorization;
  if (typeof h !== 'string' || !h.startsWith('Bearer ')) return false;
  const got = createHash('sha256').update(h.slice('Bearer '.length)).digest();
  return timingSafeEqual(got, keyHash);
}

async function readBody(req) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > BODY_LIMIT) throw new HttpError(413, 'body too large');
    chunks.push(chunk);
  }
  return Buffer.concat(chunks);
}

function extractTraceID(req) {
  const tp = req.headers.traceparent;
  if (typeof tp === 'string') {
    const m = /^00-([0-9a-f]{32})-([0-9a-f]{16})-[0-9a-f]{2}$/i.exec(tp.trim());
    if (m) return m[1].toLowerCase();
  }
  return '';
}

function defaultStructuredLog(entry) {
  console.log(JSON.stringify({ time: new Date().toISOString(), service: 'calcside-render', ...entry }));
}

function reply(res, req, log, status, body, headers = {}, metrics = null) {
  const buf = Buffer.isBuffer(body) ? body : Buffer.from(body);
  const traceparent = req.headers.traceparent;
  const outHeaders = { 'Content-Length': buf.length, ...headers };
  if (typeof traceparent === 'string' && traceparent.trim()) {
    outHeaders.traceparent = traceparent.trim();
  }
  res.writeHead(status, outHeaders);
  res.end(buf);
  const durMs = Date.now() - req._t0;
  if (metrics) {
    metrics.requestsTotal += 1;
    metrics.durationMsSum += durMs;
    if (status >= 500) metrics.errors5xx += 1;
  }
  const traceId = extractTraceID(req);
  if (log === defaultStructuredLog) {
    defaultStructuredLog({
      level: status >= 500 ? 'ERROR' : 'INFO',
      method: req.method,
      path: new URL(req.url, 'http://render').pathname,
      status,
      dur_ms: durMs,
      bytes: buf.length,
      ...(traceId ? { trace_id: traceId } : {}),
    });
  } else {
    log(`${req.method} ${req.url} ${status} ${durMs}ms ${buf.length}B`);
  }
}

function jsonError(res, req, log, status, msg, metrics = null) {
  reply(res, req, log, status, JSON.stringify({ error: msg }), { 'Content-Type': 'application/json' }, metrics);
}

// createHandler returns the request handler. `key` is the shared
// bearer secret; `pool` renders specs. Every response logs structured
// metadata — method, path, status, elapsed ms, byte count and trace_id;
// never authorization headers or spec payloads.
export function createHandler({ key, pool, log = defaultStructuredLog, isDraining = () => false }) {
  const keyHash = createHash('sha256').update(key).digest();
  const metrics = { requestsTotal: 0, errors5xx: 0, durationMsSum: 0 };
  return async function handle(req, res) {
    req._t0 = Date.now();
    const path = new URL(req.url, 'http://render').pathname;
    try {
      if (req.method === 'GET' && path === '/healthz') {
        reply(res, req, log, 200, 'ok', { 'Content-Type': 'text/plain' }, metrics);
        return;
      }
      if (req.method === 'GET' && path === '/readyz') {
        const ready = !isDraining() && !pool.closed && pool.queue.length < pool.queueSize;
        reply(res, req, log, ready ? 200 : 503, ready ? 'ready' : 'not ready', { 'Content-Type': 'text/plain' }, metrics);
        return;
      }
      if (req.method === 'GET' && path === '/metrics') {
        const active = pool.slots.filter((s) => s.busy).length;
        const body = [
          '# HELP calcside_render_requests_total Total render HTTP requests.',
          '# TYPE calcside_render_requests_total counter',
          `calcside_render_requests_total ${metrics.requestsTotal}`,
          '# HELP calcside_render_errors_5xx_total Total 5xx responses.',
          '# TYPE calcside_render_errors_5xx_total counter',
          `calcside_render_errors_5xx_total ${metrics.errors5xx}`,
          '# HELP calcside_render_duration_seconds_sum Cumulative render request latency.',
          '# TYPE calcside_render_duration_seconds_sum counter',
          `calcside_render_duration_seconds_sum ${(metrics.durationMsSum / 1000).toFixed(6)}`,
          '# HELP calcside_render_active_jobs Currently executing render jobs.',
          '# TYPE calcside_render_active_jobs gauge',
          `calcside_render_active_jobs ${active}`,
          '# HELP calcside_render_queue_depth Queued render jobs.',
          '# TYPE calcside_render_queue_depth gauge',
          `calcside_render_queue_depth ${pool.queue.length}`,
          '',
        ].join('\n');
        reply(res, req, log, 200, body, { 'Content-Type': 'text/plain; version=0.0.4; charset=utf-8' });
        return;
      }
      if (req.method !== 'POST' || path !== '/render') {
        jsonError(res, req, log, 404, 'not found', metrics);
        return;
      }
      if (!authorized(req, keyHash)) {
        jsonError(res, req, log, 401, 'unauthorized', metrics);
        return;
      }
      let body;
      try {
        body = await readBody(req);
      } catch (e) {
        if (e instanceof HttpError) {
          res.shouldKeepAlive = false;
          jsonError(res, req, log, e.status, e.message, metrics);
          return;
        }
        throw e;
      }
      let parsed;
      try {
        parsed = JSON.parse(body.toString('utf8'));
      } catch {
        jsonError(res, req, log, 400, 'invalid JSON', metrics);
        return;
      }
      if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed) || parsed.spec === undefined) {
        jsonError(res, req, log, 400, 'expected {spec, scale?, max_side?}', metrics);
        return;
      }
      const out = await pool.render({
        spec: parsed.spec,
        scale: parsed.scale,
        maxSide: parsed.max_side,
      });
      reply(res, req, log, 200, out.png, { 'Content-Type': 'image/png' }, metrics);
    } catch (e) {
      if (e instanceof QueueFullError || e instanceof ClosedError || e instanceof WorkerDiedError) {
        jsonError(res, req, log, 503, 'render unavailable', metrics);
      } else if (e instanceof TimeoutError) {
        jsonError(res, req, log, 504, 'render timeout', metrics);
      } else if (e instanceof RenderJobError) {
        jsonError(res, req, log, e.code === 'spec' ? 400 : 422, e.code === 'spec' ? 'spec rejected' : 'render failed', metrics);
      } else {
        jsonError(res, req, log, 500, 'internal error', metrics);
      }
    }
  };
}

// parseAddr splits "host:port" listen addresses — net.Server.listen
// treats a bare string as a unix socket path, so the host and port
// must be passed separately. Accepts ":8091", "127.0.0.1:8091",
// "[::1]:8091" and a bare port number.
export function parseAddr(addr) {
  if (/^\d+$/.test(addr)) return { port: Number(addr) };
  const m = /^(.*):(\d+)$/.exec(addr);
  if (!m) throw new Error(`bad listen address ${addr}`);
  let host = m[1];
  if (host.startsWith('[') && host.endsWith(']')) host = host.slice(1, -1);
  const port = Number(m[2]);
  // 0 is legal — the OS picks an ephemeral port (tests rely on it).
  if (!Number.isInteger(port) || port < 0 || port > 65535) {
    throw new Error(`bad listen address ${addr}`);
  }
  return host ? { host, port } : { port };
}

// start boots the HTTP server and worker pool. Resolves once listening;
// the returned {server, pool, port} supports graceful shutdown.
export function start({ key, addr = ':8091', concurrency = 2, queueSize = 16, timeoutMs = 5000, pool, log, isDraining } = {}) {
  if (!key || !key.trim()) throw new Error('CALCSIDE_RENDER_KEY is required');
  // Parse before spawning workers so a bad address fails fast without
  // leaking a pool.
  const listenOpts = parseAddr(addr);
  const p = pool || new RenderPool({ concurrency, queueSize, timeoutMs });
  const handler = createHandler({ key, pool: p, log, isDraining });
  const server = http.createServer((req, res) => {
    Promise.resolve(handler(req, res)).catch(() => {
      try {
        jsonError(res, req, log || defaultStructuredLog, 500, 'internal error');
      } catch {
        // socket already gone — nothing to report to
      }
    });
  });
  server.headersTimeout = 10_000;
  server.requestTimeout = Math.max(30_000, timeoutMs + 10_000);
  server.keepAliveTimeout = 60_000;
  return new Promise((resolve, reject) => {
    server.once('error', (e) => {
      p.close().catch(() => {});
      reject(e);
    });
    server.listen(listenOpts, () => {
      const address = server.address();
      const port = address && typeof address === 'object' ? address.port : null;
      resolve({ server, pool: p, port });
    });
  });
}

function intEnv(name, dflt) {
  const raw = process.env[name];
  if (raw == null || raw === '') return dflt;
  const n = Number(raw);
  if (!Number.isInteger(n) || n <= 0) throw new Error(`${name} must be a positive integer`);
  return n;
}

async function main() {
  const key = process.env.CALCSIDE_RENDER_KEY;
  if (!key || !key.trim()) {
    console.error('calcside-render: CALCSIDE_RENDER_KEY is required');
    process.exit(1);
  }
  const addr = process.env.RENDER_ADDR || ':8091';
  const concurrency = intEnv('RENDER_CONCURRENCY', 2);
  const timeoutMs = intEnv('RENDER_TIMEOUT_MS', 5000);
  let shuttingDown = false;
  const { server, pool } = await start({ key, addr, concurrency, timeoutMs, isDraining: () => shuttingDown });
  const bound = server.address();
  defaultStructuredLog({ level: 'INFO', msg: 'listening', addr: typeof bound === 'object' ? bound.address + ':' + bound.port : addr });
  const shutdown = () => {
    if (shuttingDown) return;
    shuttingDown = true;
    // Drain in-flight HTTP requests first so /readyz fails immediately and
    // active renders complete before shutting down worker threads.
    server.close(() => {
      pool.close().finally(() => process.exit(0));
    });
    setTimeout(() => {
      pool.close().finally(() => process.exit(0));
    }, 5000).unref();
  };
  process.on('SIGTERM', shutdown);
  process.on('SIGINT', shutdown);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch((e) => {
    console.error(`calcside-render: ${e.message}`);
    process.exit(1);
  });
}
