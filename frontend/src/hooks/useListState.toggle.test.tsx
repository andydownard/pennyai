import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { fetchAPI, fetchAction } from '../api'
import { useListState } from './useListState'
import type { ListItem } from '../components/ItemRow'

// FE-8. The server owns the state: the client says which state it wants ({"checked": bool},
// {"urgent": bool}) and shows what the server answers. A bare PATCH makes the server flip, so a
// retry, a replay after a housemate's tap, or two taps at once would undo each other.

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)

function mk(id: number, name: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: 'B' + id, department: 'Dairy', quantity: 1, size: '', notes: '', checked: false, urgent: false, claimed_by_id: null, claimed_by_name: '', ...extra } as unknown as ListItem
}

function setup(over: Record<string, unknown> = {}) {
  const opts = {
    currentUserId: 'u7',
    showToast: vi.fn(), showChimeIn: vi.fn(), typePennyHome: vi.fn(),
    setSwapsByItemId: vi.fn(),
    lastAdded: [] as ListItem[], setLastAdded: vi.fn(),
    lastSkipped: [] as never[], setLastSkipped: vi.fn(),
    setShowReviewSheet: vi.fn(),
    setShowDoneToast: vi.fn(), setShowFireworks: vi.fn(), setShowDoneOverlay: vi.fn(),
    setPennyChimeIn: vi.fn(),
    pushModalState: vi.fn(), popModalState: vi.fn(),
    ...over,
  }
  const hook = renderHook(() => useListState(opts as never))
  return { opts, ...hook }
}

async function load(r: ReturnType<typeof setup>, list: unknown, swaps: unknown = []) {
  api.mockImplementation(async (url: string) => (url === '/api/list' ? list : url === '/api/list/swaps' ? swaps : null) as never)
  await act(async () => { await r.result.current.reloadList() })
}

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { value: v, configurable: true })
}

/** Every request this hook sent to a state endpoint (toggle or urgent), in order. */
function stateCalls(kind: 'toggle' | 'urgent') {
  return api.mock.calls.filter(c => new RegExp(`^/api/list/\\d+/${kind}$`).test(String(c[0])))
}

/** The JSON body of one recorded request; fails the test when there is none. */
function bodyOf(call: unknown[]): unknown {
  const init = call[1] as RequestInit | undefined
  expect(init?.body, `${String(call[0])} carries a JSON body`).toBeDefined()
  return JSON.parse(String(init!.body))
}

/** The id in /api/list/{id}/toggle, for a mock that answers with the matching item. */
const idOf = (url: string) => Number(url.split('/')[3])

beforeEach(() => {
  api.mockReset(); action.mockReset()
  localStorage.clear(); sessionStorage.clear()
  setOnline(true)
})
afterEach(() => { vi.useRealTimers(); setOnline(true) })

describe('check-off online sends the wanted state', () => {
  it('checking an item asks for {checked: true}', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    api.mockClear()
    api.mockResolvedValue(mk(1, 'Milk', { checked: true }) as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(api).toHaveBeenCalledTimes(1)
    const call = api.mock.calls[0] as unknown[]
    expect(call[0]).toBe('/api/list/1/toggle')
    expect((call[1] as RequestInit).method).toBe('PATCH')
    expect(bodyOf(call)).toEqual({ checked: true })
    expect(new Headers((call[1] as RequestInit).headers).get('Content-Type')).toBe('application/json')
  })

  it('unchecking an item asks for {checked: false}', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { checked: true })])
    api.mockClear()
    api.mockResolvedValue(mk(1, 'Milk', { checked: false }) as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(bodyOf(api.mock.calls[0] as unknown[])).toEqual({ checked: false })
  })

  it('shows the wanted state at once and then what the server answers', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    let answer!: (v: unknown) => void
    api.mockImplementation((() => new Promise(res => { answer = res })) as never)
    let pending!: Promise<void>
    act(() => { pending = r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(true)
    await act(async () => { answer(mk(1, 'Milk', { checked: true, brand: 'Server' })); await pending })
    expect(r.result.current.items[0]).toMatchObject({ checked: true, brand: 'Server' })
  })

  it('a retry after a failed request asks for the same state again, so it cannot undo the first', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    api.mockClear()
    api.mockResolvedValueOnce(null as never) // the answer was lost; the server may have applied it
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(false) // shown as it was, with an error toast
    expect(r.opts.showToast).toHaveBeenCalledTimes(1)
    api.mockResolvedValueOnce(mk(1, 'Milk', { checked: true }) as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(stateCalls('toggle').map(bodyOf)).toEqual([{ checked: true }, { checked: true }])
    expect(r.result.current.items[0].checked).toBe(true)
  })
})

describe('the offline queue replays states, not flips', () => {
  async function goOnline() {
    setOnline(true)
    await act(async () => { window.dispatchEvent(new Event('online')) })
  }

  it('queues the wanted state and sends it, once, on reconnect', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    api.mockClear()
    api.mockImplementation((async (url: string) => mk(idOf(url), 'Milk', { checked: true })) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle')).toHaveLength(1)
    expect(stateCalls('toggle')[0][0]).toBe('/api/list/1/toggle')
    expect((stateCalls('toggle')[0][1] as RequestInit).method).toBe('PATCH')
    expect(bodyOf(stateCalls('toggle')[0])).toEqual({ checked: true })
  })

  it('last write wins: three taps (check, uncheck, check) replay one request that says checked', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    for (let i = 0; i < 3; i++) await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(true)
    expect(r.result.current.pendingToggleCount).toBe(1)
    api.mockClear()
    api.mockImplementation((async (url: string) => mk(idOf(url), 'Milk', { checked: true })) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle')).toHaveLength(1)
    expect(bodyOf(stateCalls('toggle')[0])).toEqual({ checked: true })
  })

  it('an even number of taps still replays the final state, because someone else may have changed the item', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(false)
    expect(r.result.current.pendingToggleCount).toBe(1)
    api.mockClear()
    api.mockImplementation((async (url: string) => mk(idOf(url), 'Milk', { checked: false })) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle')).toHaveLength(1)
    expect(bodyOf(stateCalls('toggle')[0])).toEqual({ checked: false })
  })

  it('each item keeps its own state in the queue', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs', { checked: true })])
    await act(async () => { await r.result.current.handleToggle(1) }) // check Milk
    await act(async () => { await r.result.current.handleToggle(2) }) // uncheck Eggs
    expect(r.result.current.pendingToggleCount).toBe(2)
    api.mockClear()
    api.mockImplementation((async (url: string) => mk(idOf(url), 'x')) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle').map(c => [c[0], bodyOf(c)])).toEqual([
      ['/api/list/1/toggle', { checked: true }],
      ['/api/list/2/toggle', { checked: false }],
    ])
  })

  it('Penny says changes will sync once, not on every tap of the same item', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    for (let i = 0; i < 3; i++) await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.opts.typePennyHome).toHaveBeenCalledTimes(1)
    expect(r.opts.typePennyHome).toHaveBeenCalledWith("Changes will sync when you're back online.")
  })

  it('a failed replay keeps the entry, and the next reconnect sends the same state again', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    api.mockClear()
    api.mockResolvedValue(null as never)
    await goOnline()
    await waitFor(() => expect(r.opts.showToast).toHaveBeenCalledWith(expect.stringContaining("1 change couldn't sync"), 'error'))
    expect(r.result.current.pendingToggleCount).toBe(1)
    await act(async () => { window.dispatchEvent(new Event('offline')) })
    api.mockImplementation((async (url: string) => mk(idOf(url), 'Milk', { checked: true })) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle').map(bodyOf)).toEqual([{ checked: true }, { checked: true }])
  })

  it('a state queued while a replay is in flight is kept, not dropped when the older one lands', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) }) // queue: Milk checked
    api.mockClear()
    let open!: () => void
    const gate = new Promise<void>(res => { open = res })
    api.mockImplementation((async (url: string) => { await gate; return mk(idOf(url), 'Milk', { checked: true }) }) as never)
    await goOnline() // the replay of "checked" starts and waits at the gate
    await act(async () => { window.dispatchEvent(new Event('offline')) })
    await act(async () => { await r.result.current.handleToggle(1) }) // now the shopper wants it unchecked
    expect(r.result.current.pendingToggleCount).toBe(1)
    // let the older replay land and finish
    await act(async () => { open(); await new Promise(res => setTimeout(res, 0)) })
    expect(stateCalls('toggle').map(bodyOf)).toEqual([{ checked: true }])
    expect(r.result.current.pendingToggleCount).toBe(1) // the newer state is still waiting
    api.mockClear()
    api.mockImplementation((async (url: string) => mk(idOf(url), 'Milk', { checked: false })) as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle').map(bodyOf)).toEqual([{ checked: false }])
  })

  it('guard: a second reconnect while a replay is in flight sends each entry once', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.handleToggle(2) })
    api.mockClear()
    let open!: () => void
    const gate = new Promise<void>(res => { open = res })
    api.mockImplementation((async (url: string) => { await gate; return mk(idOf(url), 'x', { checked: true }) }) as never)
    await goOnline() // replay starts and waits for the first answer
    await act(async () => { window.dispatchEvent(new Event('offline')) })
    await goOnline() // a flaky link comes back before the first replay has finished
    expect(stateCalls('toggle')).toHaveLength(1)
    await act(async () => { open() })
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(stateCalls('toggle').map(c => c[0])).toEqual(['/api/list/1/toggle', '/api/list/2/toggle'])
  })
})

describe('urgent sends the wanted state too', () => {
  it('marking urgent asks for {urgent: true}, and back to normal asks for {urgent: false}', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    api.mockClear()
    api.mockResolvedValueOnce(mk(1, 'Milk', { urgent: true }) as never)
    await act(async () => { await r.result.current.handleUrgentToggle(1) })
    api.mockResolvedValueOnce(mk(1, 'Milk', { urgent: false }) as never)
    await act(async () => { await r.result.current.handleUrgentToggle(1) })
    expect(stateCalls('urgent').map(c => [c[0], (c[1] as RequestInit).method, new Headers((c[1] as RequestInit).headers).get('Content-Type'), bodyOf(c)])).toEqual([
      ['/api/list/1/urgent', 'PATCH', 'application/json', { urgent: true }],
      ['/api/list/1/urgent', 'PATCH', 'application/json', { urgent: false }],
    ])
  })

  it('a retry after a failed request asks for the same state again', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    api.mockClear()
    api.mockResolvedValueOnce(null as never)
    await act(async () => { await r.result.current.handleUrgentToggle(1) })
    expect(r.result.current.items[0].urgent).toBe(false)
    api.mockResolvedValueOnce(mk(1, 'Milk', { urgent: true }) as never)
    await act(async () => { await r.result.current.handleUrgentToggle(1) })
    expect(stateCalls('urgent').map(bodyOf)).toEqual([{ urgent: true }, { urgent: true }])
  })
})
