// FE-13: settings toggles and the profile save roll back and say so when the
// save fails.
//
// fetchAPI resolves null on every failure and never rejects, so a .catch on it
// is dead code: a failed save used to look saved. The hook now reads the
// { ok, status } that fetchAction returns. A 401 is left to the session-expired
// handler, which already shows its own toast, so the hook adds none.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))

import { fetchAPI, fetchAction } from '../api'
import { useSettingsState } from './useSettingsState'

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)

const TOAST = 'Something went wrong. Try again.'
const OK = { ok: true, status: 200 }
const SERVER_ERROR = { ok: false, status: 500, error: 'Error 500' }
const NETWORK_ERROR = { ok: false, status: 0, error: 'Network error' }
const SESSION_EXPIRED = { ok: false, status: 401 }

function setup() {
  const opts = { screen: 'home', currentUserId: 'u1', showToast: vi.fn() }
  const hook = renderHook(() => useSettingsState(opts as never))
  return { opts, ...hook }
}

// What a PATCH to /api/settings carried.
function patched(call: number) {
  const [url, init] = action.mock.calls[call] as unknown as [string, { method: string; body: string; headers: Record<string, string> }]
  return { url, method: init.method, body: JSON.parse(init.body), headers: init.headers }
}

beforeEach(() => {
  api.mockReset()
  action.mockReset()
  // fetchAPI is what the base code called: it resolves null on every failure.
  api.mockResolvedValue(null)
  action.mockResolvedValue(OK)
  localStorage.clear()
})
afterEach(() => { vi.useRealTimers(); vi.restoreAllMocks() })

describe.each([
  {
    name: 'toggleAutotune',
    field: 'penny_autotune',
    initial: true,
    toggle: (r: ReturnType<typeof setup>) => r.result.current.toggleAutotune(),
    read: (r: ReturnType<typeof setup>) => r.result.current.pennyAutotune,
    other: (r: ReturnType<typeof setup>) => r.result.current.storeOrderEnabled,
  },
  {
    name: 'toggleStoreOrder',
    field: 'store_order_enabled',
    initial: true,
    toggle: (r: ReturnType<typeof setup>) => r.result.current.toggleStoreOrder(),
    read: (r: ReturnType<typeof setup>) => r.result.current.storeOrderEnabled,
    other: (r: ReturnType<typeof setup>) => r.result.current.pennyAutotune,
  },
])('$name', ({ field, initial, toggle, read, other }) => {
  it('a failed save (500) rolls the switch back and toasts', async () => {
    action.mockResolvedValue(SERVER_ERROR)
    const r = setup()
    act(() => toggle(r))
    expect(read(r)).toBe(!initial) // flipped at once, before the answer
    await act(async () => {})
    expect(read(r)).toBe(initial)
    expect(r.opts.showToast).toHaveBeenCalledTimes(1)
    expect(r.opts.showToast).toHaveBeenCalledWith(TOAST, 'error')
  })

  it('a failed save with no connection (status 0) rolls back and toasts too', async () => {
    action.mockResolvedValue(NETWORK_ERROR)
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(read(r)).toBe(initial)
    expect(r.opts.showToast).toHaveBeenCalledWith(TOAST, 'error')
  })

  it('a 401 adds no toast of its own: the session-expired handler owns it', async () => {
    action.mockResolvedValue(SESSION_EXPIRED)
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('a good save keeps the new value and says nothing', async () => {
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(read(r)).toBe(!initial)
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('sends one PATCH /api/settings carrying only the new value', async () => {
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(action).toHaveBeenCalledTimes(1)
    const sent = patched(0)
    expect(sent.url).toBe('/api/settings')
    expect(sent.method).toBe('PATCH')
    expect(sent.headers).toEqual({ 'Content-Type': 'application/json' })
    expect(sent.body).toEqual({ [field]: !initial })
  })

  it('a failure is not retried by itself: still one request', async () => {
    action.mockResolvedValue(SERVER_ERROR)
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    await act(async () => {})
    expect(action).toHaveBeenCalledTimes(1)
  })

  it('a failure rolls back only its own switch', async () => {
    action.mockResolvedValue(SERVER_ERROR)
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(other(r)).toBe(true)
  })

  it('flipping again after a failure sends a fresh request with the new value', async () => {
    action.mockResolvedValueOnce(SERVER_ERROR).mockResolvedValueOnce(OK)
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(read(r)).toBe(initial)
    act(() => toggle(r))
    await act(async () => {})
    expect(read(r)).toBe(!initial)
    expect(action).toHaveBeenCalledTimes(2)
    expect(patched(1).body).toEqual({ [field]: !initial })
    expect(r.opts.showToast).toHaveBeenCalledTimes(1)
  })

  it('does not go through fetchAPI, which never rejects and so can never roll back', async () => {
    const r = setup()
    act(() => toggle(r))
    await act(async () => {})
    expect(api).not.toHaveBeenCalled()
  })
})

describe('doSettingsSave (the profile auto-save)', () => {
  const save = (r: ReturnType<typeof setup>) => act(async () => { await r.result.current.doSettingsSave() })

  it('a failed save (500) toasts', async () => {
    action.mockResolvedValue(SERVER_ERROR)
    const r = setup()
    await save(r)
    expect(r.opts.showToast).toHaveBeenCalledTimes(1)
    expect(r.opts.showToast).toHaveBeenCalledWith(TOAST, 'error')
  })

  it('a failed save with no connection (status 0) toasts too', async () => {
    action.mockResolvedValue(NETWORK_ERROR)
    const r = setup()
    await save(r)
    expect(r.opts.showToast).toHaveBeenCalledWith(TOAST, 'error')
  })

  it('a 401 adds no toast of its own', async () => {
    action.mockResolvedValue(SESSION_EXPIRED)
    const r = setup()
    await save(r)
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('a good save says nothing', async () => {
    const r = setup()
    await save(r)
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('sends one PATCH /api/settings with the trimmed name and address', async () => {
    const r = setup()
    act(() => {
      r.result.current.setSettingsFirstName(' Ada ')
      r.result.current.setSettingsLastName(' King ')
      r.result.current.setSettingsAddress(' 1 Main ')
    })
    await save(r)
    expect(action).toHaveBeenCalledTimes(1)
    const sent = patched(0)
    expect(sent.url).toBe('/api/settings')
    expect(sent.method).toBe('PATCH')
    expect(sent.body).toEqual({ name: 'Ada King', address: '1 Main' })
  })

  it('after a failure the next save still goes out (the saving flag is released)', async () => {
    action.mockResolvedValueOnce(SERVER_ERROR).mockResolvedValueOnce(OK)
    const r = setup()
    await save(r)
    await save(r)
    expect(action).toHaveBeenCalledTimes(2)
    expect(r.opts.showToast).toHaveBeenCalledTimes(1)
  })

  it('a save asked for mid-flight runs once afterwards, and a failed first save does not lose it', async () => {
    let release: (v: unknown) => void = () => {}
    action.mockImplementationOnce((() => new Promise(res => { release = res })) as never)
    action.mockResolvedValue(OK)
    const r = setup()
    let first: Promise<void> = Promise.resolve()
    act(() => { first = r.result.current.doSettingsSave() })
    await act(async () => { await r.result.current.doSettingsSave(); await r.result.current.doSettingsSave() })
    expect(action).toHaveBeenCalledTimes(1)
    await act(async () => { release(SERVER_ERROR); await first })
    await act(async () => {})
    expect(action).toHaveBeenCalledTimes(2) // the queued save, once, however many were asked for
    expect(r.opts.showToast).toHaveBeenCalledTimes(1) // for the first, failed save only
  })

  it('does not go through fetchAPI, which never rejects and so can never toast', async () => {
    const r = setup()
    await save(r)
    expect(api).not.toHaveBeenCalled()
  })
})
