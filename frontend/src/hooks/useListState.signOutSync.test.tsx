import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { fetchAPI } from '../api'
import { useListState } from './useListState'
import type { ListItem } from '../components/ItemRow'

// FIX_LIST row 25 review: sign-out reloads the page, which would drop check-offs
// still queued. syncPendingToggles sends them first and reports how many still
// wait, so the app can ask before any are lost.

const api = vi.mocked(fetchAPI)

const milk = (checked = false) => ({ id: 1, name: 'Milk', brand: '', department: 'Dairy', quantity: 1, size: '', notes: '', checked, urgent: false, claimed_by_id: null, claimed_by_name: '' }) as unknown as ListItem

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { value: v, configurable: true })
}

async function queuedCheckOff() {
  setOnline(false)
  const r = renderHook(() => useListState({
    currentUserId: 'u7',
    showToast: vi.fn(), showChimeIn: vi.fn(), typePennyHome: vi.fn(),
    setSwapsByItemId: vi.fn(), lastAdded: [], setLastAdded: vi.fn(), lastSkipped: [], setLastSkipped: vi.fn(),
    setShowReviewSheet: vi.fn(), setShowDoneToast: vi.fn(), setPennyChimeIn: vi.fn(),
    pushModalState: vi.fn(), popModalState: vi.fn(),
  } as never))
  api.mockImplementation(async (url: string) => (url === '/api/list' ? [milk()] : url === '/api/list/swaps' ? [] : null) as never)
  await act(async () => { await r.result.current.reloadList() })
  await act(async () => { await r.result.current.handleToggle(1) })
  expect(r.result.current.pendingToggleCount).toBe(1)
  api.mockReset()
  return r
}

beforeEach(() => { api.mockReset() })
afterEach(() => { setOnline(true) })

describe('syncPendingToggles', () => {
  it('sends a queued check-off and reports none left', async () => {
    const r = await queuedCheckOff()
    api.mockResolvedValue(milk(true) as never)
    let left = -1
    await act(async () => { left = await r.result.current.syncPendingToggles() })
    expect(left).toBe(0)
    expect(api).toHaveBeenCalledWith('/api/list/1/toggle', expect.objectContaining({ method: 'PATCH' }))
  })

  it('reports the check-offs that still could not be sent', async () => {
    const r = await queuedCheckOff()
    api.mockResolvedValue(null as never)
    let left = -1
    await act(async () => { left = await r.result.current.syncPendingToggles() })
    expect(left).toBe(1)
  })
})
