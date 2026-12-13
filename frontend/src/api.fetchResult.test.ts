// fetchResult: like fetchAction, but it also hands back the parsed body, for a
// caller that needs the server's answer on success and on a 409 (the offline
// check-off queue adopts the current item the server returns).
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { fetchResult, setSessionExpiredHandler } from './api'

function res(status: number, body: unknown, badJson = false) {
  return { ok: status >= 200 && status < 300, status, json: async () => { if (badJson) throw new Error('bad'); return body } } as unknown as Response
}

describe('fetchResult', () => {
  const expired = vi.fn()
  beforeEach(() => { expired.mockReset(); setSessionExpiredHandler(expired); vi.stubEnv('VITE_CLERK_PUBLISHABLE_KEY', '') })
  afterEach(() => { vi.unstubAllGlobals(); vi.unstubAllEnvs() })

  it('returns ok, status and the body on success', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => res(200, { id: 1 })))
    expect(await fetchResult('/x')).toEqual({ ok: true, status: 200, data: { id: 1 } })
  })

  it('returns the body of an error answer too', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => res(409, { error: 'changed', item: { id: 1 } })))
    expect(await fetchResult('/x')).toEqual({ ok: false, status: 409, data: { error: 'changed', item: { id: 1 } } })
  })

  it('reports a network failure as status 0', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('offline') }))
    expect(await fetchResult('/x')).toEqual({ ok: false, status: 0, data: null })
  })

  it('hands a 401 to the session handler', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => res(401, {})))
    expect(await fetchResult('/x')).toEqual({ ok: false, status: 401, data: null })
    expect(expired).toHaveBeenCalledTimes(1)
  })

  it('a body that is not JSON is null, not a failure', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => res(200, null, true)))
    expect(await fetchResult('/x')).toEqual({ ok: true, status: 200, data: null })
  })
})
