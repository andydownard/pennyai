// G28: swipe-delete is deferred. The row is hidden, Penny offers "Undo" for 5 seconds, and the
// DELETE is sent only when that window ends (or something ends it early). Undo never re-inserts
// on the server and never calls /api/list/restore: the item was never deleted.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn(), fetchResult: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))
vi.mock('../analytics', () => ({ track: vi.fn() }))

import { fetchAPI, fetchAction } from '../api'
import { track } from '../analytics'
import { useListState, UNDO_WINDOW_MS, swipeItemLabel } from './useListState'
import type { ListItem } from '../components/ItemRow'

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)
const tracked = vi.mocked(track)

function mk(id: number, name: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: '', department: 'Dairy', quantity: 1, size: '', notes: '', checked: false, urgent: false, claimed_by_id: null, claimed_by_name: '', ...extra } as unknown as ListItem
}

function setup() {
  const opts = {
    currentUserId: 7,
    showToast: vi.fn(), showChimeIn: vi.fn(), typePennyHome: vi.fn(),
    showUndo: vi.fn(), hideUndo: vi.fn(),
    setSwapsByItemId: vi.fn(),
    lastAdded: [] as ListItem[], setLastAdded: vi.fn(),
    lastSkipped: [] as never[], setLastSkipped: vi.fn(),
    setShowReviewSheet: vi.fn(),
    setShowDoneToast: vi.fn(), setShowFireworks: vi.fn(), setShowDoneOverlay: vi.fn(),
    setPennyChimeIn: vi.fn(),
    pushModalState: vi.fn(), popModalState: vi.fn(),
  }
  const hook = renderHook(() => useListState(opts as never))
  return { opts, ...hook }
}

let serverList: ListItem[] = []
async function load(r: ReturnType<typeof setup>, list: ListItem[]) {
  serverList = list
  await act(async () => { await r.result.current.reloadList() })
}

// Keepalive DELETEs go straight to fetch (no token wait); the others through fetchAction.
const rawFetch = vi.fn()
const deletes = () => [...action.mock.calls, ...rawFetch.mock.calls].filter(c => (c[1] as RequestInit | undefined)?.method === 'DELETE')
const restores = () => [...api.mock.calls, ...action.mock.calls].filter(c => String(c[0]).includes('/api/list/restore'))
const ids = (r: ReturnType<typeof setup>) => r.result.current.items.map(i => i.id)
// The Undo callback Penny's bar was given for the nth swipe.
const undoFor = (r: ReturnType<typeof setup>, n = 0) => r.opts.showUndo.mock.calls[n][1] as () => void

async function flush() { await act(async () => { await Promise.resolve(); await Promise.resolve() }) }

beforeEach(() => {
  api.mockReset(); action.mockReset(); tracked.mockReset()
  serverList = []
  api.mockImplementation(async (url: string) => (url === '/api/list' ? serverList : url === '/api/list/swaps' ? [] : null) as never)
  // A DELETE that succeeds removes the item from the fake server, so a later reload agrees.
  action.mockImplementation(async (url: string, init?: RequestInit) => {
    if (init?.method === 'DELETE') serverList = serverList.filter(i => `/api/list/${i.id}` !== url)
    return { ok: true, status: 200 } as never
  })
  rawFetch.mockReset()
  rawFetch.mockImplementation(async (url: string, init?: RequestInit) => {
    if (init?.method === 'DELETE') serverList = serverList.filter(i => `/api/list/${i.id}` !== url)
    return { ok: true, status: 200 } as Response
  })
  vi.stubGlobal('fetch', rawFetch)
  vi.useFakeTimers({ shouldAdvanceTime: false })
})
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

describe('swipe delete is deferred (G28)', () => {
  it('the Undo window is 5 seconds (owner decision 2026-12-05)', () => {
    expect(UNDO_WINDOW_MS).toBe(5000)
  })

  it('hides the row and offers Undo with the name as the row shows it; no DELETE yet', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { brand: 'Horizon' }), mk(2, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    expect(ids(r)).toEqual([2])
    expect(r.opts.showUndo).toHaveBeenCalledTimes(1)
    expect(r.opts.showUndo.mock.calls[0][0]).toBe('Removed Horizon Milk.')
    expect(deletes()).toHaveLength(0)
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS - 1) })
    expect(deletes()).toHaveLength(0)
  })

  it('label: brand prefix only when the name does not already hold it', () => {
    expect(swipeItemLabel(mk(1, 'Milk', { brand: 'Horizon' }))).toBe('Horizon Milk')
    expect(swipeItemLabel(mk(1, 'Horizon Milk', { brand: 'horizon' }))).toBe('Horizon Milk')
    expect(swipeItemLabel(mk(1, 'Milk'))).toBe('Milk')
  })

  it('Undo inside the window restores the same item: zero DELETE, zero restore, list reloaded', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    const listReadsBefore = api.mock.calls.filter(c => c[0] === '/api/list').length
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS - 1) })
    await act(async () => { undoFor(r)() })
    expect(ids(r).sort()).toEqual([1, 2])
    expect(r.result.current.items.find(i => i.id === 1)?.name).toBe('Milk')
    expect(r.opts.hideUndo).toHaveBeenCalledWith('Removed Milk.', true)
    expect(api.mock.calls.filter(c => c[0] === '/api/list').length).toBe(listReadsBefore + 1)
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS * 3) })
    await flush()
    expect(deletes()).toHaveLength(0)
    expect(restores()).toHaveLength(0)
    expect(tracked).toHaveBeenCalledWith('item_swipe_undo')
    expect(tracked).not.toHaveBeenCalledWith('item_swipe_delete_committed')
  })

  it('window lapses: exactly one DELETE, Undo leaves the bar', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(deletes()[0][0]).toBe('/api/list/1')
    expect((deletes()[0][1] as RequestInit).keepalive).toBeUndefined()
    expect(r.opts.hideUndo).toHaveBeenCalledWith('Removed Milk.', false)
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS * 3) })
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(ids(r)).toEqual([2])
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('analytics carry no item name or id', async () => {
    const r = setup()
    await load(r, [mk(41, 'Milk', { brand: 'Horizon' }), mk(42, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(41) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    act(() => { r.result.current.handleSwipeDelete(42) })
    await act(async () => { undoFor(r, 1)() })
    expect(tracked.mock.calls.map(c => c[0])).toEqual(['item_swipe_delete_committed', 'item_swipe_undo'])
    for (const c of tracked.mock.calls) {
      const s = JSON.stringify(c)
      expect(s).not.toMatch(/Milk|Eggs|Horizon|41|42/)
    }
  })

  it('double and stale Undo send nothing, add nothing, show no error', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    const undo = undoFor(r)
    await act(async () => { undo() })
    const reads = api.mock.calls.length
    await act(async () => { undo() })
    expect(api.mock.calls.length).toBe(reads)
    expect(ids(r).filter(i => i === 1)).toHaveLength(1)

    // Stale: the window for item 2 lapsed and its DELETE went out; Undo afterwards does nothing.
    act(() => { r.result.current.handleSwipeDelete(2) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    const calls = api.mock.calls.length + action.mock.calls.length
    await act(async () => { undoFor(r, 1)() })
    expect(api.mock.calls.length + action.mock.calls.length).toBe(calls)
    expect(ids(r)).toEqual([1])
    expect(r.opts.showToast).not.toHaveBeenCalled()
    expect(deletes()).toHaveLength(1)
  })

  it('a second swipe in the window commits the first at once; Undo applies to the second only', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs'), mk(3, 'Bread')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { r.result.current.handleSwipeDelete(2) })
    await flush()
    expect(deletes().map(c => c[0])).toEqual(['/api/list/1'])
    expect(r.opts.showUndo.mock.calls.map(c => c[0])).toEqual(['Removed Milk.', 'Removed Eggs.'])
    // The first message's Undo is stale now.
    await act(async () => { undoFor(r, 0)() })
    expect(ids(r)).toEqual([3])
    await act(async () => { undoFor(r, 1)() })
    expect(ids(r).sort()).toEqual([2, 3].sort())
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS * 2) })
    await flush()
    expect(deletes().map(c => c[0])).toEqual(['/api/list/1'])
  })

  it('swiping the same row twice in the window is one pending delete', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(r.opts.showUndo).toHaveBeenCalledTimes(1)
  })

  it('commitPendingDelete(true) (left home) sends at once, once, with keepalive', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    expect(r.result.current.pendingUndoMessage()).toBe('Removed Milk.')
    act(() => { r.result.current.commitPendingDelete(true) })
    // Sent in the same tick, with no token wait, so it leaves an unloading page.
    expect(rawFetch).toHaveBeenCalledTimes(1)
    act(() => { r.result.current.commitPendingDelete(true) })
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(deletes()[0][1]).toEqual({ method: 'DELETE', keepalive: true, credentials: 'include' })
    expect(action).not.toHaveBeenCalled()
    expect(r.result.current.pendingUndoMessage()).toBeNull()
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS * 2) })
    await flush()
    expect(deletes()).toHaveLength(1)
  })

  it('a list reload (SSE list-update) during the window does not bring the hidden row back', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs'), mk(3, 'Bread')])
    expect(ids(r).sort()).toEqual([2, 3])
    expect(deletes()).toHaveLength(0)
  })

  it('a reload while the committed DELETE is in flight does not bring the row back', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    let finish: (v: unknown) => void = () => {}
    action.mockImplementationOnce(() => new Promise(res => { finish = res }) as never)
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    expect(ids(r)).toEqual([2])
    await act(async () => { finish({ ok: true, status: 200 }) })
    await load(r, [mk(2, 'Eggs')])
    expect(ids(r)).toEqual([2])
  })

  for (const [what, fire] of [
    ['visibilitychange to hidden', () => {
      Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
      document.dispatchEvent(new Event('visibilitychange'))
    }],
    ['pagehide', () => { window.dispatchEvent(new Event('pagehide')) }],
  ] as const) {
    it(`${what} commits at once with keepalive`, async () => {
      const r = setup()
      await load(r, [mk(1, 'Milk')])
      act(() => { r.result.current.handleSwipeDelete(1) })
      act(() => { fire() })
      await flush()
      Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
      expect(deletes()).toHaveLength(1)
      expect(deletes()[0][1]).toEqual({ method: 'DELETE', keepalive: true, credentials: 'include' })
    })
  }

  it('visibilitychange to visible does not commit', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    act(() => { document.dispatchEvent(new Event('visibilitychange')) })
    await flush()
    expect(deletes()).toHaveLength(0)
  })

  it('unmount commits a pending delete', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    r.unmount()
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(deletes()[0][1]).toEqual({ method: 'DELETE', keepalive: true, credentials: 'include' })
  })

  it('DELETE 404: no error toast, row stays gone', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    action.mockResolvedValueOnce({ ok: false, status: 404 } as never)
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    expect(ids(r)).toEqual([2])
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('DELETE 401: no rollback, no toast (session handler takes over)', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')])
    action.mockResolvedValueOnce({ ok: false, status: 401 } as never)
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    expect(ids(r)).toEqual([])
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  for (const [what, mock] of [
    ['500', () => action.mockResolvedValueOnce({ ok: false, status: 500 } as never)],
    ['network throw', () => action.mockRejectedValueOnce(new Error('x'))],
  ] as const) {
    it(`DELETE ${what}: the row comes back once and the existing error toast shows`, async () => {
      const r = setup()
      await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
      mock()
      act(() => { r.result.current.handleSwipeDelete(1) })
      act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
      await flush()
      expect(ids(r).sort()).toEqual([1, 2])
      expect(r.opts.showToast).toHaveBeenCalledTimes(1)
      expect(r.opts.showToast).toHaveBeenCalledWith("Couldn't delete that item — please try again", 'error')
    })
  }

  it('after a failed DELETE the list is reloaded, so a housemate edit made in the window shows', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    action.mockResolvedValueOnce({ ok: false, status: 500 } as never)
    act(() => { r.result.current.handleSwipeDelete(1) })
    serverList = [mk(1, 'Oat milk'), mk(2, 'Eggs')] // renamed by a housemate during the window
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush(); await flush()
    expect(r.result.current.items.find(i => i.id === 1)?.name).toBe('Oat milk')
    expect(r.result.current.items.filter(i => i.id === 1)).toHaveLength(1)
  })

  for (const [what, mock] of [
    ['500', () => rawFetch.mockResolvedValueOnce({ ok: false, status: 500 } as Response)],
    ['network throw', () => rawFetch.mockRejectedValueOnce(new Error('x'))],
  ] as const) {
    it(`keepalive DELETE ${what}: the row comes back with the error toast`, async () => {
      const r = setup()
      await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
      mock()
      act(() => { r.result.current.handleSwipeDelete(1) })
      act(() => { r.result.current.commitPendingDelete(true) })
      await flush(); await flush()
      expect(ids(r).sort()).toEqual([1, 2])
      expect(r.opts.showToast).toHaveBeenCalledWith("Couldn't delete that item — please try again", 'error')
    })
  }

  // Release review #7: the delayed DELETE carries the version seen at swipe time, so a
  // housemate's re-add or quantity change in the window is never erased.
  it('the DELETE carries the version the row had at swipe time', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { version: '77' }), mk(2, 'Eggs')])
    act(() => { r.result.current.handleSwipeDelete(1) })
    serverList = [mk(1, 'Milk', { version: '78', quantity: 3 }), mk(2, 'Eggs')]
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush()
    expect(deletes()).toHaveLength(1)
    expect(deletes()[0][0]).toBe('/api/list/1?version=77')
  })

  it('the keepalive DELETE carries the version too', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { version: '9' })])
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { r.result.current.commitPendingDelete(true) })
    await flush()
    expect(deletes()[0][0]).toBe('/api/list/1?version=9')
  })

  it('DELETE 409 (a housemate changed it): no error toast, the list reloads and shows their change', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk', { version: '77' }), mk(2, 'Eggs')])
    action.mockResolvedValueOnce({ ok: false, status: 409 } as never)
    act(() => { r.result.current.handleSwipeDelete(1) })
    serverList = [mk(1, 'Milk', { version: '78', quantity: 3 }), mk(2, 'Eggs')]
    act(() => { vi.advanceTimersByTime(UNDO_WINDOW_MS) })
    await flush(); await flush()
    const milk = r.result.current.items.filter(i => i.id === 1)
    expect(milk).toHaveLength(1)
    expect(milk[0].quantity).toBe(3)
    expect(r.opts.showToast).not.toHaveBeenCalledWith("Couldn't delete that item — please try again", 'error')
    expect(r.opts.showToast).toHaveBeenCalledWith('This item just changed, so it stayed on your list.')
  })

  it('keepalive DELETE 404 is done: no toast, row stays gone', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    rawFetch.mockResolvedValueOnce({ ok: false, status: 404 } as Response)
    act(() => { r.result.current.handleSwipeDelete(1) })
    act(() => { r.result.current.commitPendingDelete(true) })
    await flush()
    expect(ids(r)).toEqual([2])
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })
})
