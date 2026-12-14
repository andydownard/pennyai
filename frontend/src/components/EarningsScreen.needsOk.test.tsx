// PR 160 ChatGPT re-check item 8: a rebate whose receipt has a line waiting
// for the shopper's OK says so, links straight to that receipt, and is never
// read as an ended swap.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, within } from '@testing-library/react'

vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI } from '../api'
import { EarningsScreen } from './EarningsScreen'

vi.setConfig({ testTimeout: 20_000 })

const ENDED = /This swap ended before your receipt came in/

const row = (id: number, state: string, cents: number, extra: Record<string, unknown> = {}) => ({
  id, offer_brand: 'Kroger', offer_product: `eggs ${id}`, competitor_product: '', original_item_name: 'eggs',
  amount_cents: cents, status: 'pending', state, created_at: '2026-11-03 10:00:00',
  attachment_path: '', available_on: '', receipt_due: '', paid_at: '', sent_to: '', ...extra,
})

const balance = (over: Record<string, unknown>) => ({
  transactions: [], total_cents: 0, available_cents: 0, coming_cents: 0, needs_receipt_cents: 0, sending_cents: 0,
  paid_cents: 0, venmo_username: '', last_payout: null, celebrate: null, cashout_enabled: true, failed_payouts: [], ...over,
})

beforeEach(() => {
  vi.mocked(fetchAPI).mockReset()
})

function open(over: Record<string, unknown>, onOpenReceipt = vi.fn()) {
  vi.mocked(fetchAPI).mockResolvedValue(balance(over) as never)
  render(<EarningsScreen onBack={vi.fn()} onViewReceipts={vi.fn()} onOpenReceipt={onOpenReceipt} />)
  return onOpenReceipt
}

describe('A rebate waiting for the shopper\'s OK', () => {
  it('opens to its receipt and never says the swap ended', async () => {
    const onOpenReceipt = open({ transactions: [row(1, 'needs_ok', 200, { review_receipt_id: 77 })], coming_cents: 200 })
    fireEvent.click(await screen.findByRole('button', { name: 'Kroger eggs 1, $2.00, Coming' }))
    const sheet = screen.getByRole('dialog', { name: 'Kroger eggs 1' })
    expect(within(sheet).getByText('Your receipt is in. Penny needs your OK on one item.')).toBeInTheDocument()
    expect(within(sheet).queryByText(ENDED)).not.toBeInTheDocument()
    fireEvent.click(within(sheet).getByRole('button', { name: 'Check your receipt' }))
    expect(onOpenReceipt).toHaveBeenCalledWith(77)
  })

  it('the Coming card asks for the OK and links to the receipt, never "No action needed"', async () => {
    const onOpenReceipt = open({
      transactions: [row(1, 'checking', 100), row(2, 'needs_ok', 200, { review_receipt_id: 78 })],
      coming_cents: 300,
    })
    expect(await screen.findByText('$3.00 coming.')).toBeInTheDocument()
    expect(screen.getByText('One item needs your OK.')).toBeInTheDocument()
    expect(screen.queryByText(/No action needed/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Check your receipt' }))
    expect(onOpenReceipt).toHaveBeenCalledWith(78)
  })

  it('counts every rebate that waits for an OK', async () => {
    open({
      transactions: [row(1, 'needs_ok', 100, { review_receipt_id: 78 }), row(2, 'needs_ok', 200, { review_receipt_id: 79 })],
      coming_cents: 300,
    })
    expect(await screen.findByText('2 items need your OK.')).toBeInTheDocument()
  })
})
