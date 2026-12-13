// Review #3 and #5: the header's available balance loads on every signed-in
// entry (not only Home), a failed load is not $0.00, and the receipt reminder
// has its own server subtotal.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'
import { useEarningsSummary } from './useEarningsSummary'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))
import { fetchAPI } from '../api'
const api = vi.mocked(fetchAPI)

beforeEach(() => api.mockReset())

describe('useEarningsSummary', () => {
  it('does not load before sign-in', () => {
    renderHook(() => useEarningsSummary(false, 'home'))
    expect(api).not.toHaveBeenCalled()
  })

  it('loads on a direct Savings entry, not only Home', async () => {
    api.mockResolvedValue({ available_cents: 400, needs_receipt_cents: 80, total_cents: 780 })
    const { result } = renderHook(() => useEarningsSummary(true, 'earnings'))
    await waitFor(() => expect(result.current.availableCents).toBe(400))
    expect(result.current.needsReceiptCents).toBe(80)
    expect(result.current.totalCents).toBe(780)
  })

  it('loads again on each screen change', async () => {
    api.mockResolvedValue({ available_cents: 0, needs_receipt_cents: 0, total_cents: 0 })
    const { rerender } = renderHook(({ s }) => useEarningsSummary(true, s), { initialProps: { s: 'home' } })
    await waitFor(() => expect(api).toHaveBeenCalledTimes(1))
    rerender({ s: 'receipts' })
    await waitFor(() => expect(api).toHaveBeenCalledTimes(2))
  })

  it('a failed load is "not loaded" (null), never $0.00', async () => {
    api.mockResolvedValueOnce({ available_cents: 400, needs_receipt_cents: 0, total_cents: 400 }).mockResolvedValueOnce(null)
    const { result } = renderHook(() => useEarningsSummary(true, 'home'))
    await waitFor(() => expect(result.current.availableCents).toBe(400))
    await act(async () => { await result.current.refresh() })
    expect(result.current.availableCents).toBeNull()
  })

  it('an answer without a balance is "not loaded" too', async () => {
    api.mockResolvedValue({ error: 'Failed to load earnings' })
    const { result } = renderHook(() => useEarningsSummary(true, 'home'))
    await act(async () => { await result.current.refresh() })
    expect(result.current.availableCents).toBeNull()
  })

  it('refresh picks up a new receipt-required amount (after an accept)', async () => {
    api.mockResolvedValueOnce({ available_cents: 0, needs_receipt_cents: 0, total_cents: 0 })
      .mockResolvedValueOnce({ available_cents: 0, needs_receipt_cents: 150, total_cents: 150 })
    const { result } = renderHook(() => useEarningsSummary(true, 'home'))
    await waitFor(() => expect(result.current.availableCents).toBe(0))
    await act(async () => { await result.current.refresh() })
    expect(result.current.needsReceiptCents).toBe(150)
    expect(result.current.availableCents).toBe(0)
  })
})
