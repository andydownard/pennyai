import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { renderHook } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI } from '../api'
import { ReceiptScreen } from './ReceiptScreen'
import { useEarningsSummary } from '../hooks/useEarningsSummary'

// Fable re-check item 4: an item waiting for the shopper's OK is not "needs a
// receipt". Home links to that receipt, which opens on arrival with a plain
// question.

const receipt = (id: number) => ({
  id, image_hash: 'h', items_found: 2, items_matched: 1, store_name: 'Kroger',
  transaction_date: '2026-12-12', total_cents: 900, status: 'done', swaps_verified: 0,
  created_at: '2026-12-12T12:00:00Z',
})

describe('needs your OK', () => {
  beforeEach(() => { vi.mocked(fetchAPI).mockReset() })

  it('the summary reads how many items wait for an OK and which receipt to open', async () => {
    vi.mocked(fetchAPI).mockResolvedValue({ available_cents: 0, needs_receipt_cents: 0, total_cents: 200, needs_ok_count: 1, needs_ok_receipt_id: 9 } as never)
    const { result } = renderHook(() => useEarningsSummary(true, 'home'))
    await waitFor(() => expect(result.current.needsOkCount).toBe(1))
    expect(result.current.needsOkReceiptId).toBe(9)
    expect(result.current.needsReceiptCents).toBe(0)
  })

  it('an older server without the fields reads as nothing waiting', async () => {
    vi.mocked(fetchAPI).mockResolvedValue({ available_cents: 0, needs_receipt_cents: 0, total_cents: 0 } as never)
    const { result } = renderHook(() => useEarningsSummary(true, 'home'))
    await waitFor(() => expect(result.current.availableCents).toBe(0))
    expect(result.current.needsOkCount).toBe(0)
    expect(result.current.needsOkReceiptId).toBe(0)
  })

  it('the Receipts screen opens the linked receipt and asks plainly', async () => {
    vi.mocked(fetchAPI).mockImplementation(((url: string) => Promise.resolve(
      url === '/api/receipts' ? [receipt(8), receipt(9)]
        : url === '/api/receipts/9/items' ? [{ id: 1, raw_text: 'HELLMANNS LT MAYO', price_cents: 549, quantity: 1, matched_name: 'Hellmanns Light Mayo', confidence: 'low' }]
          : [],
    )) as never)
    const used = vi.fn()
    render(<ReceiptScreen onSnapReceipt={vi.fn()} openReceiptId={9} onOpenReceiptUsed={used} />)
    expect(await screen.findByText('Is this what you bought?')).toBeInTheDocument()
    expect(screen.getByText("I couldn't read one line clearly. Tap Yes if it's the item shown, or No if it isn't.")).toBeInTheDocument()
    expect(fetchAPI).toHaveBeenCalledWith('/api/receipts/9/items')
    // The link is used once, so a later visit to Receipts opens the list.
    expect(used).toHaveBeenCalledTimes(1)
  })

  it('an unknown receipt id opens nothing, and the link is still used up', async () => {
    vi.mocked(fetchAPI).mockImplementation(((url: string) => Promise.resolve(url === '/api/receipts' ? [receipt(8)] : [])) as never)
    const used = vi.fn()
    render(<ReceiptScreen onSnapReceipt={vi.fn()} openReceiptId={42} onOpenReceiptUsed={used} />)
    await waitFor(() => expect(used).toHaveBeenCalledTimes(1))
    expect(fetchAPI).not.toHaveBeenCalledWith('/api/receipts/42/items')
  })

  it('without a link, Receipts opens the list and uses nothing', async () => {
    vi.mocked(fetchAPI).mockImplementation(((url: string) => Promise.resolve(url === '/api/receipts' ? [receipt(8)] : [])) as never)
    const used = vi.fn()
    render(<ReceiptScreen onSnapReceipt={vi.fn()} onOpenReceiptUsed={used} />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalledWith('/api/receipts'))
    expect(fetchAPI).toHaveBeenCalledTimes(1)
    expect(used).not.toHaveBeenCalled()
  })
})
