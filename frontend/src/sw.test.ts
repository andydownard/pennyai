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

interface StubWindow { url: string; focus: ReturnType<typeof vi.fn> }

function loadWorker(cacheKeys: string[] = [], windows: StubWindow[] = []) {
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
    clients: {
      claim: vi.fn(),
      matchAll: vi.fn((_opts: unknown) => Promise.resolve(windows)),
      openWindow: vi.fn((_url: string) => Promise.resolve(null)),
    },
    registration: { showNotification: vi.fn((_title: string, _opts: unknown) => Promise.resolve()) },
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

// Household nudges (web push). The server sends {"title": "..."} and nothing
// else; a push must always show a notification, so anything unreadable still
// shows a plain one. Tapping a nudge opens the app.
describe('service worker: household nudges', () => {
  function pushEvent(data: unknown) {
    return {
      data: data === undefined ? null : { json: () => (typeof data === 'string' ? JSON.parse(data) : data) },
      waitUntil: vi.fn(),
    }
  }

  it('shows the nudge the server sent, as the title', async () => {
    const w = loadWorker()
    const e = pushEvent({ title: 'Someone in your household is at the store' })
    w.handlers.push(e)
    await e.waitUntil.mock.calls[0][0]
    expect(w.self.registration.showNotification).toHaveBeenCalledTimes(1)
    const [title, opts] = w.self.registration.showNotification.mock.calls[0] as [string, { icon: string }]
    expect(title).toBe('Someone in your household is at the store')
    expect(opts.icon).toBe('/penny.png?v=2')
  })

  it.each([
    ['no data', undefined],
    ['data that is not JSON', 'not json'],
    ['JSON with no title', { body: 'x' }],
  ])('still shows a plain Groflo note for %s', async (_name, data) => {
    const w = loadWorker()
    const e = pushEvent(data)
    w.handlers.push(e)
    await e.waitUntil.mock.calls[0][0]
    expect(w.self.registration.showNotification).toHaveBeenCalledWith('Groflo', expect.anything())
  })

  function clickEvent() {
    return { notification: { close: vi.fn() }, waitUntil: vi.fn() }
  }

  it('a tap focuses the open app', async () => {
    const app = { url: `${ORIGIN}/settings`, focus: vi.fn(() => Promise.resolve()) }
    const w = loadWorker([], [{ url: 'https://elsewhere.test/', focus: vi.fn() }, app])
    const e = clickEvent()
    w.handlers.notificationclick(e)
    await e.waitUntil.mock.calls[0][0]
    expect(e.notification.close).toHaveBeenCalledTimes(1)
    expect(app.focus).toHaveBeenCalledTimes(1)
    expect(w.self.clients.openWindow).not.toHaveBeenCalled()
  })

  it('a tap opens the shopping app rather than focus a brand portal or embed window', async () => {
    const brand = { url: `${ORIGIN}/brand/dashboard`, focus: vi.fn(() => Promise.resolve()) }
    const embed = { url: `${ORIGIN}/embed/list`, focus: vi.fn(() => Promise.resolve()) }
    const w = loadWorker([], [brand, embed])
    const e = clickEvent()
    w.handlers.notificationclick(e)
    await e.waitUntil.mock.calls[0][0]
    expect(brand.focus).not.toHaveBeenCalled()
    expect(embed.focus).not.toHaveBeenCalled()
    expect(w.self.clients.openWindow).toHaveBeenCalledWith('/')
  })

  it('a tap opens the app when the open window cannot be focused', async () => {
    const app = { url: `${ORIGIN}/`, focus: vi.fn(() => Promise.reject(new Error('not allowed'))) }
    const w = loadWorker([], [app])
    const e = clickEvent()
    w.handlers.notificationclick(e)
    await e.waitUntil.mock.calls[0][0]
    expect(w.self.clients.openWindow).toHaveBeenCalledWith('/')
  })

  it('a tap opens the app when it is not open', async () => {
    const w = loadWorker()
    const e = clickEvent()
    w.handlers.notificationclick(e)
    await e.waitUntil.mock.calls[0][0]
    expect(e.notification.close).toHaveBeenCalledTimes(1)
    expect(w.self.clients.openWindow).toHaveBeenCalledWith('/')
  })
})
