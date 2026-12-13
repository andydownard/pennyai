import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn(), fetchResult: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { fetchAPI, fetchAction, fetchResult } from '../api'
import { memoryOpStore, setOpStore, clearOfflineQueue, type OpStore } from '../offlineQueue'
import { useListState } from './useListState'
import type { ListItem } from '../components/ItemRow'

// FE-8 and Build requirement 7 (FIX_LIST row 29). Every check-off goes through one durable queue
// of "set checked to X" operations. Each carries an operation id (the server applies it once) and
// the item version the shopper saw (a newer change by someone else wins: 409 with the current
// item). The queue survives a reload, queues on any failed request (not only when the browser
// says offline), and is dropped on sign-out or a household change. "All changes synced" only
// after the server has acknowledged every change.

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)
const result = vi.mocked(fetchResult)

function mk(id: number, name: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: 'B' + id, department: 'Dairy', quantity: 1, size: '', notes: '', checked: false, urgent: false, claimed_by_id: null, claimed_by_name: '', check_version: 0, ...extra } as unknown as ListItem
}

let store: OpStore

function setup(over: Record<string, unknown> = {}) {
  const opts = {
    currentUserId: 'u7', householdId: 70,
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
  const hook = renderHook((p: typeof opts) => useListState(p as never), { initialProps: opts })
  return { opts, ...hook }
}

async function load(r: ReturnType<typeof setup>, list: unknown) {
  api.mockImplementation(async (url: string) => (url === '/api/list' ? list : url === '/api/list/swaps' ? [] : null) as never)
  await act(async () => { await r.result.current.reloadList() })
}

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { value: v, configurable: true })
}

/** The JSON bodies of every check-off request, in order. */
function sent(): Record<string, unknown>[] {
  return result.mock.calls
    .filter(c => /^\/api\/list\/\d+\/toggle$/.test(String(c[0])))
    .map(c => ({ url: c[0], ...JSON.parse(String((c[1] as RequestInit).body)) }))
}

const ok = (item: ListItem) => ({ ok: true, status: 200, data: item })
const idOf = (url: string) => Number(url.split('/')[3])
/** A server that sets what it is asked and bumps the version. */
function serverSets(name = 'x') {
  result.mockImplementation((async (url: string, init?: RequestInit) => {
    const b = JSON.parse(String(init!.body))
    return ok(mk(idOf(url), name, { checked: b.checked, check_version: (b.version ?? 0) + 1 }))
  }) as never)
}

async function goOnline() {
  setOnline(true)
  await act(async () => { window.dispatchEvent(new Event('online')) })
}

beforeEach(() => {
  api.mockReset(); action.mockReset(); result.mockReset()
  store = memoryOpStore()
  setOpStore(store)
  localStorage.clear(); sessionStorage.clear()
  setOnline(true)
})
afterEach(() => { vi.useRealTimers(); setOnline(true); setOpStore(null) })

describe('a check-off sends the wanted state with an operation id and the version', () => {
  it('sends {checked, op_id, version} as a PATCH with JSON', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { check_version: 4 })])
    result.mockResolvedValue(ok(mk(1, 'Milk', { checked: true, check_version: 5 })) as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    const call = result.mock.calls[0]
    expect(call[0]).toBe('/api/list/1/toggle')
    expect((call[1] as RequestInit).method).toBe('PATCH')
    expect(new Headers((call[1] as RequestInit).headers).get('Content-Type')).toBe('application/json')
    const body = JSON.parse(String((call[1] as RequestInit).body))
    expect(body).toMatchObject({ checked: true, version: 4 })
    expect(typeof body.op_id).toBe('string')
    expect(r.result.current.items[0]).toMatchObject({ checked: true, check_version: 5 })
    expect(r.result.current.pendingToggleCount).toBe(0)
  })

  it('unchecking asks for {checked: false}', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { checked: true })])
    serverSets()
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(sent()[0]).toMatchObject({ checked: false })
  })

  it('shows the wanted state at once, then what the server answers', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    let answer!: (v: unknown) => void
    result.mockImplementation((() => new Promise(res => { answer = res })) as never)
    let pending!: Promise<void>
    act(() => { pending = r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(true)
    await waitFor(() => expect(result).toHaveBeenCalled()) // saved to the queue first, then sent
    expect(r.result.current.items[0].checked).toBe(true)
    await act(async () => { answer(ok(mk(1, 'Milk', { checked: true, brand: 'Server', check_version: 1 }))); await pending })
    expect(r.result.current.items[0]).toMatchObject({ checked: true, brand: 'Server' })
  })

  it('celebrates once the last item is checked', async () => {
    vi.useFakeTimers()
    const r = setup()
    await act(async () => { r.result.current.setItems([mk(1, 'Milk', { checked: true }), mk(2, 'Eggs')]) })
    serverSets('Eggs')
    await act(async () => { await r.result.current.handleToggle(2) })
    act(() => { vi.advanceTimersByTime(300) })
    expect(r.opts.setShowDoneToast).toHaveBeenCalledWith(true)
  })
})

describe('queue on a failed request, not only when the browser says offline', () => {
  it('a network failure with the browser online keeps the change shown and queued', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValue({ ok: false, status: 0, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(true)
    expect(r.result.current.pendingToggleCount).toBe(1)
    expect(r.result.current.syncWaiting).toBe(true)
    expect(r.opts.showToast).not.toHaveBeenCalled()
    expect(r.opts.typePennyHome).toHaveBeenCalledWith("Changes will sync when you're back online.")
    expect(await store.all()).toHaveLength(1)
  })

  it.each([500, 502, 429])('a %i answer keeps the change queued', async status => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValue({ ok: false, status, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.pendingToggleCount).toBe(1)
  })

  it('the retry sends the same operation id, so the server can drop a duplicate', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValueOnce({ ok: false, status: 0, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    serverSets('Milk')
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    const [first, second] = sent()
    expect(second.op_id).toBe(first.op_id)
    expect(second).toMatchObject({ checked: true, version: 0 })
  })

  it('retries on a timer after a failure', async () => {
    vi.useFakeTimers()
    const r = setup()
    await act(async () => { r.result.current.setItems([mk(1, 'Milk')]) })
    result.mockResolvedValueOnce({ ok: false, status: 0, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    serverSets('Milk')
    await act(async () => { await vi.advanceTimersByTimeAsync(20_000) })
    expect(r.result.current.pendingToggleCount).toBe(0)
  })

  it('while the browser says offline nothing is sent until it is back', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(result).not.toHaveBeenCalled()
    expect(r.result.current.syncWaiting).toBe(true)
    serverSets('Milk')
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()).toHaveLength(1)
  })
})

describe('queued changes', () => {
  it('last write wins for a change not yet sent: three taps offline send one request', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    for (let i = 0; i < 3; i++) await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0].checked).toBe(true)
    expect(r.result.current.pendingToggleCount).toBe(1)
    expect(await store.all()).toHaveLength(1)
    serverSets()
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()).toHaveLength(1)
    expect(sent()[0]).toMatchObject({ checked: true })
  })

  it('a change the server may already have is never replaced; the next one waits behind it with the new version', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { check_version: 3 })])
    result.mockResolvedValueOnce({ ok: false, status: 0, data: null } as never) // the answer was lost
    await act(async () => { await r.result.current.handleToggle(1) }) // wants checked
    setOnline(false)
    await act(async () => { await r.result.current.handleToggle(1) }) // now wants unchecked
    expect(r.result.current.pendingToggleCount).toBe(2)
    serverSets()
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    const s = sent()
    expect(s.map(b => [b.checked, b.version])).toEqual([[true, 3], [true, 3], [false, 4]])
    expect(s[1].op_id).toBe(s[0].op_id)
    expect(s[2].op_id).not.toBe(s[0].op_id)
    expect(r.result.current.items[0].checked).toBe(false)
  })

  it('each item keeps its own change, sent in the order made', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs', { checked: true })])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.handleToggle(2) })
    serverSets()
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent().map(b => [b.url, b.checked])).toEqual([['/api/list/1/toggle', true], ['/api/list/2/toggle', false]])
  })

  it('Penny says changes will sync once, not on every tap', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    for (const id of [1, 2, 1]) await act(async () => { await r.result.current.handleToggle(id) })
    expect(r.opts.typePennyHome).toHaveBeenCalledTimes(1)
  })

  it('a second reconnect while sending sends each change once', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.handleToggle(2) })
    let open!: () => void
    const gate = new Promise<void>(res => { open = res })
    result.mockImplementation((async (url: string) => { await gate; return ok(mk(idOf(url), 'x', { checked: true, check_version: 1 })) }) as never)
    await goOnline()
    await goOnline()
    expect(sent()).toHaveLength(1)
    await act(async () => { open() })
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent().map(b => b.url)).toEqual(['/api/list/1/toggle', '/api/list/2/toggle'])
  })
})

describe('the server answer settles each change', () => {
  it('409: someone changed the item since; the current item wins and the change is dropped', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValue({ ok: false, status: 409, data: { error: 'changed', item: mk(1, 'Milk', { checked: false, check_version: 2 }) } } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.items[0]).toMatchObject({ checked: false, check_version: 2 })
    expect(r.result.current.pendingToggleCount).toBe(0)
    expect(await store.all()).toEqual([])
  })

  it('404: the item is gone or the shopper left the household; the change is dropped and the list reloads', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    result.mockResolvedValue({ ok: false, status: 404, data: { error: 'Item not found' } } as never)
    api.mockClear()
    api.mockImplementation(async (url: string) => (url === '/api/list' ? [mk(2, 'Eggs')] : []) as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    await waitFor(() => expect(r.result.current.items.map(i => i.id)).toEqual([2]))
    expect(r.result.current.pendingToggleCount).toBe(0)
  })

  it('"All changes synced" shows only after the server acknowledged every change', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.justSynced).toBe(false)
    result.mockResolvedValueOnce({ ok: false, status: 503, data: null } as never)
    await goOnline()
    await waitFor(() => expect(result).toHaveBeenCalledTimes(1))
    expect(r.result.current.justSynced).toBe(false) // back online, but not acknowledged
    expect(r.result.current.syncWaiting).toBe(true)
    serverSets('Milk')
    await goOnline()
    await waitFor(() => expect(r.result.current.justSynced).toBe(true))
    expect(r.result.current.syncWaiting).toBe(false)
  })

  it('a normal online check-off never says "synced"', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    serverSets('Milk')
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.justSynced).toBe(false)
  })
})

describe('the queue is durable and scoped to account and household', () => {
  it('a reload keeps the queue: the new page shows the change and sends it', async () => {
    setOnline(false)
    const first = setup()
    await load(first, [mk(1, 'Milk')])
    await act(async () => { await first.result.current.handleToggle(1) })
    first.unmount()

    const r = setup()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(1))
    await load(r, [mk(1, 'Milk')]) // the server does not have it yet
    expect(r.result.current.items[0].checked).toBe(true)
    serverSets('Milk')
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()).toHaveLength(1)
    expect(sent()[0]).toMatchObject({ checked: true })
  })

  it('another account on the same phone never sends the last one\'s changes', async () => {
    setOnline(false)
    const first = setup()
    await load(first, [mk(1, 'Milk')])
    await act(async () => { await first.result.current.handleToggle(1) })
    first.unmount()

    const r = setup({ currentUserId: 'someone-else' })
    await waitFor(async () => expect(await store.all()).toEqual([]))
    expect(r.result.current.pendingToggleCount).toBe(0)
    await goOnline()
    expect(result).not.toHaveBeenCalled()
  })

  it('a household change drops the queue', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    r.rerender({ ...r.opts, householdId: 71 })
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(await store.all()).toEqual([])
    await goOnline()
    expect(result).not.toHaveBeenCalled()
  })

  it('dropOfflineQueue (sign-out) empties memory and storage', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.dropOfflineQueue() })
    expect(r.result.current.pendingToggleCount).toBe(0)
    expect(await store.all()).toEqual([])
    await goOnline()
    expect(result).not.toHaveBeenCalled()
  })

  it('sign-out from elsewhere in the app (clearOfflineQueue) means the queued changes are never sent', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await clearOfflineQueue() })
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(result).not.toHaveBeenCalled()
  })

  it('a list reload keeps queued changes on screen', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    await load(r, [mk(1, 'Milk', { checked: false })])
    expect(r.result.current.items[0].checked).toBe(true)
  })
})

describe('PR 164 review', () => {
  it('#1 every op names the account and household it was queued in', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    serverSets()
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(sent()[0]).toMatchObject({ user_id: 'u7', household_id: 70 })
  })

  it('#1 a scope refusal drops the change quietly and takes the server list', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValue({ ok: false, status: 409, data: { error: 'x', reason: 'scope' } } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    await waitFor(() => expect(r.result.current.items[0].checked).toBe(false))
    expect(r.result.current.pendingToggleCount).toBe(0)
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('(a) a version conflict tells the shopper, and drops the later changes for that item', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    result.mockResolvedValueOnce({ ok: false, status: 0, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    setOnline(false)
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.result.current.pendingToggleCount).toBe(2)
    result.mockResolvedValue({ ok: false, status: 409, data: { reason: 'version', item: mk(1, 'Milk', { checked: true, check_version: 5 }) } } as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()).toHaveLength(2) // the retry of the first; the second was dropped, not sent
    expect(r.result.current.items[0]).toMatchObject({ checked: true, check_version: 5 })
    expect(r.opts.typePennyHome).toHaveBeenCalledWith('Milk changed on another phone. Tap again if you still need it.')
  })

  it('#4 the next change for an item starts from the version the last one committed, not a newer one', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { check_version: 3 })])
    result.mockResolvedValueOnce({ ok: false, status: 0, data: null } as never)
    await act(async () => { await r.result.current.handleToggle(1) })
    setOnline(false)
    await act(async () => { await r.result.current.handleToggle(1) }) // the undo, queued behind
    // The retry is a replay: it committed at 4, though a housemate has since made it 9.
    result.mockResolvedValueOnce(ok(mk(1, 'Milk', { checked: true, check_version: 9, op_version: 4 } as Partial<ListItem>)) as never)
    result.mockResolvedValueOnce({ ok: false, status: 409, data: { reason: 'version', item: mk(1, 'Milk', { checked: true, check_version: 9 }) } } as never)
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()[2]).toMatchObject({ checked: false, version: 4 })
  })

  it('#6 a newer tap replaces an unsent change in one storage step', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    const replace = vi.spyOn(store, 'replace')
    await act(async () => { await r.result.current.handleToggle(1) })
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(replace).toHaveBeenCalledTimes(1)
    expect(await store.all()).toHaveLength(1)
  })

  it('#6 a failed save on the phone is shown, and the change is still sent', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    vi.spyOn(store, 'put').mockRejectedValue(new Error('quota'))
    serverSets()
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(r.opts.showToast).toHaveBeenCalledWith("Couldn't save this change on your phone.", 'error')
    expect(sent()).toHaveLength(1)
  })

  it('(d) a tap before the household is known waits, then goes out under the first confirmed scope', async () => {
    const r = setup({ householdId: null })
    await load(r, [mk(1, 'Milk')])
    serverSets()
    await act(async () => { await r.result.current.handleToggle(1) })
    expect(result).not.toHaveBeenCalled()
    expect(r.result.current.pendingToggleCount).toBe(1)
    r.rerender({ ...r.opts, householdId: 70 })
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()[0]).toMatchObject({ checked: true, user_id: 'u7', household_id: 70 })
  })

  it('#5 losing the household (a failed lookup) keeps the queue; only a confirmed change drops it', async () => {
    setOnline(false)
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    await act(async () => { await r.result.current.handleToggle(1) })
    r.rerender({ ...r.opts, householdId: null })
    await act(async () => { await Promise.resolve() })
    expect(r.result.current.pendingToggleCount).toBe(1)
    expect(await store.all()).toHaveLength(1)
    r.rerender({ ...r.opts, householdId: 70 })
    serverSets()
    await goOnline()
    await waitFor(() => expect(r.result.current.pendingToggleCount).toBe(0))
    expect(sent()).toHaveLength(1)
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
    const calls = api.mock.calls.filter(c => /\/urgent$/.test(String(c[0])))
    expect(calls.map(c => JSON.parse(String((c[1] as RequestInit).body)))).toEqual([{ urgent: true }, { urgent: false }])
  })
})
