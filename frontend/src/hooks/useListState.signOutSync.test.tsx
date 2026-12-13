import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn(), fetchResult: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { fetchAPI, fetchResult } from '../api'
import { memoryOpStore, setOpStore, clearOfflineQueue } from '../offlineQueue'
import { useListState } from './useListState'
import type { ListItem } from '../components/ItemRow'

// FIX_LIST row 25 review: sign-out reloads the page and then drops the durable
// check-off queue (PR 164). syncPendingToggles sends what is queued first,
// through the queue's own flush, and reports how many still wait, so the app
// can ask before any are lost.

const api = vi.mocked(fetchAPI)
const result = vi.mocked(fetchResult)

const milk = (checked = false) => ({ id: 1, name: 'Milk', brand: '', department: 'Dairy', quantity: 1, size: '', notes: '', checked, urgent: false, claimed_by_id: null, claimed_by_name: '', check_version: 0 }) as unknown as ListItem

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { value: v, configurable: true })
}

/** A check-off made offline: it waits in the queue. */
async function queuedCheckOff() {
  setOnline(false)
  const r = renderHook(() => useListState({
    currentUserId: 'u7', householdId: 70,
    showToast: vi.fn(), showChimeIn: vi.fn(), typePennyHome: vi.fn(),
    setSwapsByItemId: vi.fn(), lastAdded: [], setLastAdded: vi.fn(), lastSkipped: [], setLastSkipped: vi.fn(),
    setShowReviewSheet: vi.fn(), setShowDoneToast: vi.fn(), setPennyChimeIn: vi.fn(),
    pushModalState: vi.fn(), popModalState: vi.fn(),
  } as never))
  api.mockImplementation(async (url: string) => (url === '/api/list' ? [milk()] : url === '/api/list/swaps' ? [] : null) as never)
  await act(async () => { await r.result.current.reloadList() })
  await act(async () => { await r.result.current.handleToggle(1) })
  expect(r.result.current.pendingToggleCount).toBe(1)
  expect(result).not.toHaveBeenCalled()
  return r
}

beforeEach(() => {
  api.mockReset(); result.mockReset()
  setOpStore(memoryOpStore())
})
afterEach(async () => {
  setOnline(true)
  await clearOfflineQueue()
  setOpStore(null)
})

describe('syncPendingToggles', () => {
  it('sends a queued check-off and reports none left', async () => {
    const r = await queuedCheckOff()
    setOnline(true)
    result.mockResolvedValue({ ok: true, status: 200, data: milk(true) } as never)
    let left = -1
    await act(async () => { left = await r.result.current.syncPendingToggles() })
    expect(left).toBe(0)
    expect(result).toHaveBeenCalledWith('/api/list/1/toggle', expect.objectContaining({ method: 'PATCH' }))
  })

  it('reports the check-offs that still could not be sent', async () => {
    const r = await queuedCheckOff()
    setOnline(true)
    result.mockResolvedValue({ ok: false, status: 503, data: null } as never)
    let left = -1
    await act(async () => { left = await r.result.current.syncPendingToggles() })
    expect(left).toBe(1)
  })

  it('while still offline, sends nothing and reports what waits', async () => {
    const r = await queuedCheckOff()
    let left = -1
    await act(async () => { left = await r.result.current.syncPendingToggles() })
    expect(left).toBe(1)
    expect(result).not.toHaveBeenCalled()
  })
})
