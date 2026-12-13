// PANEL-C A6: a rebate whose swap ended before the receipt came in shows the
// "Ended" badge, the caption in place of the state line, the amount struck in
// secondary text with "No rebate" for screen readers, and no receipt step.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, within, fireEvent } from '@testing-library/react'

vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI } from '../api'
import { EarningsScreen } from './EarningsScreen'

const CAPTION = "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."

const tx = (id: number, status: string, cents: number) => ({
  id, offer_brand: 'Acme', offer_product: 'Organic Milk', competitor_product: 'milk', original_item_name: 'milk',
  amount_cents: cents, status, created_at: '2026-12-03 10:00:00', attachment_path: '',
})

function load(payload: Record<string, unknown>) {
  vi.mocked(fetchAPI).mockResolvedValue(payload as never)
  return render(<EarningsScreen onBack={vi.fn()} onViewReceipts={vi.fn()} />)
}

describe('EarningsScreen ended row', () => {
  beforeEach(() => vi.mocked(fetchAPI).mockReset())

  it('shows Ended, the caption, a struck amount read as No rebate, and no receipt step', async () => {
    const { container } = load({ transactions: [tx(1, 'ended', 500)], total_cents: 0, pending_cents: 0, paid_cents: 0 })
    expect(await screen.findByText(CAPTION)).toBeInTheDocument()
    expect(screen.getByText('Ended')).toBeInTheDocument()
    expect(screen.queryByText('Coming')).not.toBeInTheDocument()

    const amount = container.querySelector('[data-ended-amount]') as HTMLElement
    expect(amount).toHaveStyle({ color: 'var(--text-secondary)' })
    const struck = amount.querySelector('s')!
    expect(struck.textContent).toBe('$5.00')
    expect(struck).toHaveAttribute('aria-hidden', 'true')
    expect(within(amount).getByText('No rebate')).toHaveClass('sr-only')

    fireEvent.click(screen.getByRole('button', { name: /Organic Milk, No rebate, Ended/ }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).queryByRole('button', { name: /Add receipt|Upload receipt/ })).not.toBeInTheDocument()
  })

  it('leaves other rows as they were', async () => {
    load({ transactions: [tx(1, 'ended', 500), tx(2, 'pending', 200)], total_cents: 200, pending_cents: 200, paid_cents: 0 })
    await screen.findByText(CAPTION)
    expect(screen.getAllByText(CAPTION)).toHaveLength(1)
    expect(screen.getByText('Needs a receipt')).toBeInTheDocument()
    expect(screen.getAllByText('Up to $2.00').length).toBeGreaterThan(0)
  })
})
