import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn(), fetchResult: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { fetchAPI, fetchAction } from '../api'
import { useListState } from './useListState'
import type { ListItem } from '../components/ItemRow'

// FE-3. fetchAPI never throws: it answers null for a network error, a 5xx and bad JSON. The hook
// used to treat that null as "nothing to show", so a household with a full list saw Penny's empty
// state. It now says the load failed (listLoadFailed) and keeps the last good list on screen.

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

/** One reload of the list, with /api/list and /api/list/swaps answering as given. */
async function load(r: ReturnType<typeof setup>, list: unknown, swaps: unknown = []) {
  api.mockImplementation(async (url: string) => (url === '/api/list' ? list : url === '/api/list/swaps' ? swaps : null) as never)
  await act(async () => { await r.result.current.reloadList() })
}

beforeEach(() => {
  api.mockReset(); action.mockReset()
  localStorage.clear(); sessionStorage.clear()
})
afterEach(() => { vi.useRealTimers() })

describe('useListState failed load', () => {
  it('is not failed while the first load is still in flight', () => {
    const r = setup()
    expect(r.result.current.listLoading).toBe(true)
    expect(r.result.current.listLoadFailed).toBe(false)
  })

  it('reports a failed first load: failed on, loading off, no items invented', async () => {
    const r = setup()
    await load(r, null)
    expect(r.result.current.listLoadFailed).toBe(true)
    expect(r.result.current.listLoading).toBe(false)
    expect(r.result.current.items).toEqual([])
  })

  it('a failed refresh keeps the last good list and still says it failed', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk'), mk(2, 'Eggs')])
    expect(r.result.current.items).toHaveLength(2)
    expect(r.result.current.listLoadFailed).toBe(false)
    await load(r, null)
    expect(r.result.current.items.map(i => i.name)).toEqual(['Eggs', 'Milk'])
    expect(r.result.current.listLoadFailed).toBe(true)
    expect(r.result.current.listLoading).toBe(false)
  })

  it('recovers: the next good load clears the failure', async () => {
    const r = setup()
    await load(r, null)
    expect(r.result.current.listLoadFailed).toBe(true)
    await load(r, [mk(1, 'Milk')])
    expect(r.result.current.listLoadFailed).toBe(false)
    expect(r.result.current.items.map(i => i.name)).toEqual(['Milk'])
  })

  it('a good load with no items is an empty list, not a failure', async () => {
    const r = setup()
    await load(r, [])
    expect(r.result.current.listLoadFailed).toBe(false)
    expect(r.result.current.items).toEqual([])
  })

  it('a deals failure alone is not a list failure', async () => {
    const r = setup()
    await load(r, [mk(1, 'Milk')], null)
    expect(r.result.current.listLoadFailed).toBe(false)
    expect(r.result.current.items).toHaveLength(1)
  })

  it('a deals request that throws is not a list failure either', async () => {
    const r = setup()
    api.mockImplementation((url: string) => (url === '/api/list' ? Promise.resolve([mk(1, 'Milk')]) : Promise.reject(new Error('x'))) as never)
    await act(async () => { await r.result.current.reloadList() })
    expect(r.result.current.listLoadFailed).toBe(false)
    expect(r.result.current.items).toHaveLength(1)
  })

  it('a failed list is a failure even when the deals came back', async () => {
    const r = setup()
    await load(r, null, [{ item_id: 1, deal_id: 9 }])
    expect(r.result.current.listLoadFailed).toBe(true)
  })

  it('a 401 is not a failed load: the session handler has already sent the shopper to sign in', async () => {
    const r = setup()
    await load(r, null) // an earlier failure is on screen
    expect(r.result.current.listLoadFailed).toBe(true)
    // fetchAPI calls the app's session handler, which tells the hook, then answers null
    api.mockImplementation((async (url: string) => {
      if (url === '/api/list') r.result.current.noteSessionExpired()
      return null
    }) as never)
    await act(async () => { await r.result.current.reloadList() })
    expect(r.result.current.listLoadFailed).toBe(false)
    expect(r.result.current.listLoading).toBe(false)
  })

  it('a session that expired before this load began does not hide this load failing', async () => {
    const r = setup()
    act(() => r.result.current.noteSessionExpired())
    await load(r, null)
    expect(r.result.current.listLoadFailed).toBe(true)
  })
})
