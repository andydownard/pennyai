// A session that expires mid-use. fetchAPI and fetchAction tell the app about a
// 401 (the app then shows the login screen), and about nothing else: a server
// error or a dead connection must never read as "signed out". fetchResult's
// 401 is in api.fetchResult.test.ts.
//
// Also here: newAttemptKey, which names one attempt of a money action. Two
// attempts sharing a key would be taken by the server as one.

import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { fetchAPI, fetchAction, newAttemptKey, setSessionExpiredHandler } from './api'

function answer(status: number, body: unknown = {}, badJson = false) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => { if (badJson) throw new SyntaxError('not JSON'); return body },
  } as unknown as Response
}

function serverSays(status: number, body: unknown = {}, badJson = false) {
  vi.stubGlobal('fetch', vi.fn(async () => answer(status, body, badJson)))
}

describe('a session that expires mid-use', () => {
  const expired = vi.fn()

  beforeEach(() => {
    expired.mockReset()
    setSessionExpiredHandler(expired)
    vi.stubEnv('VITE_CLERK_PUBLISHABLE_KEY', '')
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  describe('fetchAPI', () => {
    it('tells the app once on a 401 and gives the caller nothing', async () => {
      serverSays(401, { error: 'Not logged in' })
      await expect(fetchAPI('/api/list')).resolves.toBeNull()
      expect(expired).toHaveBeenCalledTimes(1)
    })

    it('does not take a server error for an expired session', async () => {
      serverSays(500, { error: 'boom' })
      await expect(fetchAPI('/api/list')).resolves.toBeNull()
      expect(expired).not.toHaveBeenCalled()
    })

    it('does not take a dead connection for an expired session', async () => {
      vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('offline') }))
      await expect(fetchAPI('/api/list')).resolves.toBeNull()
      expect(expired).not.toHaveBeenCalled()
    })

    it('gives the caller nothing, and does not throw, when the answer is not JSON', async () => {
      serverSays(200, null, true)
      await expect(fetchAPI('/api/list')).resolves.toBeNull()
      expect(expired).not.toHaveBeenCalled()
    })
  })

  describe('fetchAction', () => {
    it('tells the app once on a 401 and reports the 401 as a failure', async () => {
      serverSays(401)
      await expect(fetchAction('/api/list/clear', { method: 'POST' })).resolves.toEqual({ ok: false, status: 401 })
      expect(expired).toHaveBeenCalledTimes(1)
    })

    // The Rally hand-off's first try can beat Clerk's token and get a 401; it
    // retries on its own, and that must not show "Session expired".
    it('stays quiet about a 401 when the caller asks, and still reports it', async () => {
      serverSays(401)
      await expect(fetchAction('/auth/clerk/exchange', { method: 'POST' }, { quiet401: true })).resolves.toEqual({ ok: false, status: 401 })
      expect(expired).not.toHaveBeenCalled()
    })

    it('does not take a refusal or a server error for an expired session', async () => {
      serverSays(403, { error: 'Admins only' })
      await expect(fetchAction('/api/admin/x', { method: 'POST' })).resolves.toEqual({ ok: false, status: 403, error: 'Admins only' })
      serverSays(500, { error: 'boom' })
      await expect(fetchAction('/api/admin/x', { method: 'POST' })).resolves.toEqual({ ok: false, status: 500, error: 'boom' })
      expect(expired).not.toHaveBeenCalled()
    })

    it('names the status when an error answer carries no message', async () => {
      serverSays(502, null, true)
      await expect(fetchAction('/api/list/clear', { method: 'POST' })).resolves.toEqual({ ok: false, status: 502, error: 'Error 502' })
    })

    it('still reports success when the body it was asked to read is not JSON', async () => {
      serverSays(200, null, true)
      await expect(fetchAction('/api/x', { method: 'POST' }, { readBody: true })).resolves.toEqual({ ok: true, status: 200, data: undefined })
    })
  })

  // The app registers its handler again whenever it changes. Handlers must not
  // pile up, or one expiry would show "Session expired" more than once.
  it('is heard only by the newest handler', async () => {
    const newest = vi.fn()
    setSessionExpiredHandler(newest)
    serverSays(401)

    await fetchAPI('/api/list')

    expect(newest).toHaveBeenCalledTimes(1)
    expect(expired).not.toHaveBeenCalled()
  })
})

describe('newAttemptKey', () => {
  afterEach(() => vi.unstubAllGlobals())

  const distinct = (n: number) => new Set(Array.from({ length: n }, () => newAttemptKey())).size

  it('gives each attempt its own key', () => {
    expect(distinct(50)).toBe(50)
  })

  it('still gives each attempt its own key on a browser without crypto.randomUUID', () => {
    vi.stubGlobal('crypto', {})
    expect(distinct(50)).toBe(50)
  })
})
