// public/sw.js is plain JavaScript the browser runs outside the app, so this
// test loads its source and runs it against a stub worker scope: no browser,
// no network. What it pins down:
//   - it handles same-origin GETs only (Clerk's Frontend API and Clerk JS live on
//     another origin and must never be cached or served stale);
//   - it never caches a failed page (a deploy-time 502 must not become the
//     offline shell);
//   - the cache name moved on, so the cache that already holds Clerk responses
//     is purged on the next visit.

import { describe, it, expect, vi } from 'vitest'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const SRC = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), '../public/sw.js'), 'utf8')
const ORIGIN = 'https://groflo.test'

type Handler = (event: unknown) => void

interface StubResponse { ok: boolean; status: number; type: string; clone: () => StubResponse }

function response(over: Partial<Omit<StubResponse, 'clone'>> = {}): StubResponse {
  const r: StubResponse = { ok: true, status: 200, type: 'basic', ...over, clone: () => ({ ...r }) }
  return r
}

function loadWorker(cacheKeys: string[] = []) {
  const handlers: Record<string, Handler> = {}
  const cache = {
    put: vi.fn(() => Promise.resolve()),
    addAll: vi.fn(() => Promise.resolve()),
  }
  const caches = {
    open: vi.fn((_name: string) => Promise.resolve(cache)),
    match: vi.fn((_req: unknown) => Promise.resolve(undefined as unknown)),
    keys: vi.fn(() => Promise.resolve(cacheKeys)),
    delete: vi.fn((_name: string) => Promise.resolve(true)),
  }
  const self = {
    addEventListener: (type: string, fn: Handler) => { handlers[type] = fn },
    skipWaiting: vi.fn(),
    clients: { claim: vi.fn() },
    location: { origin: ORIGIN },
  }
  const fetchStub = vi.fn((_req: unknown) => Promise.resolve(response() as unknown))
  new Function('self', 'caches', 'fetch', SRC)(self, caches, fetchStub)
  return { handlers, cache, caches, self, fetchStub }
}

function fetchEvent(url: string, init: { method?: string; mode?: string } = {}) {
  return {
    request: { url, method: init.method ?? 'GET', mode: init.mode ?? 'cors' },
    respondWith: vi.fn(),
  }
}

const flush = () => new Promise(resolve => setTimeout(resolve, 0))

/** Runs the fetch handler and returns what it answered with (undefined when it stood aside). */
async function dispatch(w: ReturnType<typeof loadWorker>, e: ReturnType<typeof fetchEvent>) {
  w.handlers.fetch(e)
  const served = e.respondWith.mock.calls.length ? await (e.respondWith.mock.calls[0] as unknown[])[0] : undefined
  await flush()
  return served
}

describe('service worker: install and activate', () => {
  it('precaches the app shell into groflo-v8', async () => {
    const w = loadWorker()
    const e = { waitUntil: vi.fn() }
    w.handlers.install(e)
    await e.waitUntil.mock.calls[0][0]
    expect(w.caches.open).toHaveBeenCalledWith('groflo-v8')
    expect(w.cache.addAll).toHaveBeenCalledTimes(1)
    expect(w.self.skipWaiting).toHaveBeenCalledTimes(1)
  })

  it('purges every older cache, groflo-v7 (which holds Clerk responses) included, and keeps groflo-v8', async () => {
    const w = loadWorker(['groflo-v7', 'groflo-v8'])
    const e = { waitUntil: vi.fn() }
    w.handlers.activate(e)
    await e.waitUntil.mock.calls[0][0]
    expect(w.caches.delete).toHaveBeenCalledTimes(1)
    expect(w.caches.delete).toHaveBeenCalledWith('groflo-v7')
    expect(w.self.clients.claim).toHaveBeenCalledTimes(1)
  })
})

describe('service worker: what it leaves alone', () => {
  it.each([
    'https://clerk.rallytasks.com/v1/client',
    'https://clerk.rallytasks.com/v1/me/sessions/active',
    'https://clerk.rallytasks.com/npm/@clerk/clerk-js@5/dist/clerk.browser.js',
    'https://images.example.com/logo.png',
  ])('does not touch a cross-origin GET: %s', async url => {
    const w = loadWorker()
    const e = fetchEvent(url)
    await dispatch(w, e)
    expect(e.respondWith).not.toHaveBeenCalled()
    expect(w.fetchStub).not.toHaveBeenCalled()
    expect(w.cache.put).not.toHaveBeenCalled()
  })

  it.each(['POST', 'PUT', 'PATCH', 'DELETE'])('does not touch a same-origin %s', async method => {
    const w = loadWorker()
    const e = fetchEvent(`${ORIGIN}/share`, { method })
    await dispatch(w, e)
    expect(e.respondWith).not.toHaveBeenCalled()
    expect(w.cache.put).not.toHaveBeenCalled()
  })

  it.each(['/api/list', '/auth/clerk/exchange', '/brand/login'])('still bypasses %s', async path => {
    const w = loadWorker()
    const e = fetchEvent(`${ORIGIN}${path}`)
    await dispatch(w, e)
    expect(e.respondWith).not.toHaveBeenCalled()
    expect(w.cache.put).not.toHaveBeenCalled()
  })
})

describe('service worker: navigations (network first)', () => {
  it('does not cache a 502 page, and still hands it to the browser', async () => {
    const w = loadWorker()
    const bad = response({ ok: false, status: 502 })
    w.fetchStub.mockResolvedValue(bad)
    const served = await dispatch(w, fetchEvent(`${ORIGIN}/`, { mode: 'navigate' }))
    expect(served).toBe(bad)
    expect(w.cache.put).not.toHaveBeenCalled()
  })

  it('caches a good page', async () => {
    const w = loadWorker()
    w.fetchStub.mockResolvedValue(response())
    await dispatch(w, fetchEvent(`${ORIGIN}/`, { mode: 'navigate' }))
    expect(w.cache.put).toHaveBeenCalledTimes(1)
  })

  it('falls back to the cached shell when the network is down', async () => {
    const w = loadWorker()
    const shell = response()
    w.fetchStub.mockRejectedValue(new Error('offline'))
    w.caches.match.mockResolvedValue(shell)
    const served = await dispatch(w, fetchEvent(`${ORIGIN}/`, { mode: 'navigate' }))
    expect(served).toBe(shell)
    expect(w.caches.match).toHaveBeenCalledWith('/')
  })
})

describe('service worker: static files (stale while revalidate)', () => {
  it('caches a good same-origin image once', async () => {
    const w = loadWorker()
    const fresh = response()
    w.fetchStub.mockResolvedValue(fresh)
    const served = await dispatch(w, fetchEvent(`${ORIGIN}/penny.png`))
    expect(served).toBe(fresh)
    expect(w.cache.put).toHaveBeenCalledTimes(1)
  })

  it('serves the cached copy at once and refreshes it behind the scenes', async () => {
    const w = loadWorker()
    const stale = response()
    w.caches.match.mockResolvedValue(stale)
    w.fetchStub.mockResolvedValue(response())
    const served = await dispatch(w, fetchEvent(`${ORIGIN}/penny.png`))
    expect(served).toBe(stale)
    expect(w.cache.put).toHaveBeenCalledTimes(1)
  })

  it('does not cache a failed response', async () => {
    const w = loadWorker()
    w.fetchStub.mockResolvedValue(response({ ok: false, status: 404 }))
    await dispatch(w, fetchEvent(`${ORIGIN}/missing.png`))
    expect(w.cache.put).not.toHaveBeenCalled()
  })

  it.each(['opaque', 'cors', 'opaqueredirect'])('does not cache a %s response', async type => {
    const w = loadWorker()
    w.fetchStub.mockResolvedValue(response({ type }))
    await dispatch(w, fetchEvent(`${ORIGIN}/penny.png`))
    expect(w.cache.put).not.toHaveBeenCalled()
  })
})

describe('service worker: hashed build assets (cache first)', () => {
  const asset = `${ORIGIN}/assets/index.abcdef12.js`

  it('serves a cached asset without touching the network', async () => {
    const w = loadWorker()
    const cached = response()
    w.caches.match.mockResolvedValue(cached)
    const served = await dispatch(w, fetchEvent(asset))
    expect(served).toBe(cached)
    expect(w.fetchStub).not.toHaveBeenCalled()
  })

  it('caches a good asset and not a failed one', async () => {
    const good = loadWorker()
    good.fetchStub.mockResolvedValue(response())
    await dispatch(good, fetchEvent(asset))
    expect(good.cache.put).toHaveBeenCalledTimes(1)

    const bad = loadWorker()
    bad.fetchStub.mockResolvedValue(response({ ok: false, status: 404 }))
    await dispatch(bad, fetchEvent(asset))
    expect(bad.cache.put).not.toHaveBeenCalled()
  })
})
