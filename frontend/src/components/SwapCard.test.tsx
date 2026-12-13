// Tapping a deal must show it is working and stop further taps until the
// server has answered. A second tap while it works would double-accept.
// FIX_LIST 13: a paid swap always says "Sponsored · Brand" and explains itself.
// FIX_LIST 47: it is called a saving only when the unit price is lower.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act, fireEvent } from '@testing-library/react'
import { SwapCard, formatReceiptBy, type SwapOffer } from './SwapCard'

vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))

const swap: SwapOffer = {
  deal_id: 1, item_id: 2, offer_brand: 'Magic Spoon', offer_product: 'Magic Spoon Cereal',
  discount_cents: 150, offer_price_cents: 598, original_price_cents: 748,
  offer_size: '7 oz', original_size: '18 oz', offer_unit_price: '$1.28/oz', original_unit_price: '$0.33/oz',
  savings_percent: 0, why_bullets: null, deal_type: 'bogo',
}

describe('SwapCard accept', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('spins and goes inactive until the accept has finished', async () => {
    let finish: () => void = () => {}
    const onAccept = vi.fn(() => new Promise<void>(r => { finish = r }))
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={vi.fn()} />)
    const accept = screen.getByRole('button', { name: /^Swap/ })
    expect(accept).not.toBeDisabled()

    fireEvent.click(accept)
    await act(async () => { vi.advanceTimersByTime(500) })

    expect(onAccept).toHaveBeenCalledTimes(1)
    expect(accept).toBeDisabled()
    expect(accept).toHaveAttribute('aria-busy', 'true')
    expect(screen.getByTestId('swap-spinner')).toBeInTheDocument()

    // A second tap while it works does nothing.
    fireEvent.click(accept)
    await act(async () => { vi.advanceTimersByTime(500) })
    expect(onAccept).toHaveBeenCalledTimes(1)

    await act(async () => { finish() })
    expect(accept).not.toBeDisabled()
    expect(screen.queryByTestId('swap-spinner')).not.toBeInTheDocument()
  })

  it('becomes tappable again if the accept fails', async () => {
    const onAccept = vi.fn(() => Promise.reject(new Error('network')))
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={vi.fn()} />)
    const accept = screen.getByRole('button', { name: /^Swap/ })
    fireEvent.click(accept)
    await act(async () => { vi.advanceTimersByTime(500) })
    expect(accept).not.toBeDisabled()
  })

  it('a double tap in the same tick sends exactly one accept', async () => {
    const onAccept = vi.fn(() => new Promise<void>(() => {}))
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={vi.fn()} />)
    const accept = screen.getByRole('button', { name: /^Swap/ })
    act(() => { fireEvent.click(accept); fireEvent.click(accept) })
    await act(async () => { vi.advanceTimersByTime(1000) })
    expect(onAccept).toHaveBeenCalledTimes(1)
  })

  it('a decline tap while an accept is in flight does nothing', async () => {
    const onAccept = vi.fn(() => new Promise<void>(() => {}))
    const onDecline = vi.fn()
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={onDecline} />)
    fireEvent.click(screen.getByRole('button', { name: /^Swap/ }))
    await act(async () => { vi.advanceTimersByTime(500) })
    fireEvent.click(screen.getByRole('button', { name: /Decline swap/ }))
    await act(async () => { vi.advanceTimersByTime(1000) })
    expect(onDecline).not.toHaveBeenCalled()
  })
})

describe('SwapCard disclosure and price', () => {
  it('says Sponsored and the brand before anything else', () => {
    render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByText('Sponsored · Magic Spoon')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Why this?' })).toBeInTheDocument()
  })

  it('states the price, the most back, and the receipt deadline', () => {
    render(<SwapCard swap={{ ...swap, receipt_by: '2030-12-19T12:00:00Z' }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByText(
      'Pay $5.98 at the store. Up to $1.50 back after Penny checks your receipt. Add it by Thu, Dec 19.',
    )).toBeInTheDocument()
  })

  it('uses the fully free cap as the amount back and skips a missing price', () => {
    render(<SwapCard swap={{ ...swap, deal_type: 'fully_free', discount_cents: 0, max_rebate_cents: 349, offer_price_cents: 0 }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByText('Up to $3.49 back after Penny checks your receipt.')).toBeInTheDocument()
  })

  it('never calls a pricier unit price a saving: the rebate only', () => {
    const { container } = render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(container.textContent).not.toMatch(/save|less per/i)
    expect(screen.getByRole('button', { name: /^Swap/ }).getAttribute('aria-label')).not.toMatch(/save/i)
  })

  it('names the unit saving when the unit price is lower', () => {
    render(<SwapCard swap={{ ...swap, savings_percent: 20 }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByText('20% less per unit.')).toBeInTheDocument()
  })

  it('keeps an allergen warning on the card', () => {
    render(<SwapCard swap={{ ...swap, allergen_warning: 'Contains peanuts.' }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Contains peanuts.')
  })

  it('has no em dash in its copy', () => {
    const { container } = render(<SwapCard swap={{ ...swap, trial_size: '2 oz', deal_type: 'trial', trial_product_name: 'Sampler' }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(container.textContent).not.toContain('—')
  })
})

// Review #7: a free trial is added beside the item, never "instead of" it.
describe('SwapCard free trial', () => {
  const trial: SwapOffer = { ...swap, deal_type: 'trial', trial_product_name: 'Sampler', trial_size: '2 oz', competitor_product: 'Cheerios', offer_size: '7 oz' }
  it('says Add free trial, keeps the original, and never says instead of', () => {
    const { container } = render(<SwapCard swap={trial} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'Add free trial: Magic Spoon Sampler' })).toHaveTextContent('Add free trial')
    expect(screen.getByText('2 oz. Keep your original item.')).toBeInTheDocument()
    expect(container.textContent).not.toMatch(/instead of/i)
    expect(screen.queryByRole('button', { name: /^Swap/ })).toBeNull()
  })
  it('explains the trial in Why this?', () => {
    render(<SwapCard swap={trial} onAccept={vi.fn()} onDecline={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    expect(screen.getByRole('dialog', { name: 'Why this?' })).toHaveTextContent('Magic Spoon pays Groflo when you add the free trial.')
  })
})

// Review #1: the deadline is the shopper's local date, with the time when it is close.
describe('formatReceiptBy', () => {
  const now = new Date(2026, 11, 12, 9, 0)
  it('shows the date alone when two or more days away', () => {
    expect(formatReceiptBy(new Date(2026, 11, 19, 12, 0).toISOString(), now)).toBe('Sat, Dec 19')
  })
  it('adds the local time inside two days', () => {
    expect(formatReceiptBy(new Date(2026, 11, 13, 15, 0).toISOString(), now)).toBe('Sun, Dec 13 at 3:00 PM')
  })
  it('is empty for no or bad dates', () => {
    expect(formatReceiptBy(undefined, now)).toBe('')
    expect(formatReceiptBy('nope', now)).toBe('')
  })
})

describe('SwapCard Why this?', () => {
  it('explains who pays and what brands never see', () => {
    render(<SwapCard swap={{ ...swap, competitor_product: 'Cheerios' }} itemName="Cereal" onAccept={vi.fn()} onDecline={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    const sheet = screen.getByRole('dialog', { name: 'Why this?' })
    expect(sheet).toHaveTextContent('Cheerios is on your list. Magic Spoon pays Groflo when you swap.')
    expect(sheet).toHaveTextContent('Brands never see your name or your list.')
  })

  it('falls back to the list item name', () => {
    render(<SwapCard swap={swap} itemName="Cereal" onAccept={vi.fn()} onDecline={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    expect(screen.getByRole('dialog', { name: 'Why this?' })).toHaveTextContent('Cereal is on your list.')
  })

  it('keeps the brand\'s own points apart, labeled as the brand\'s', () => {
    render(<SwapCard swap={{ ...swap, why_bullets: ['Less sugar'] }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.queryByText('Less sugar')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    expect(screen.getByText('From Magic Spoon')).toBeInTheDocument()
    expect(screen.getByText('Less sugar')).toBeInTheDocument()
  })

  it('offers to turn off sponsored deals', () => {
    const off = vi.fn()
    render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={vi.fn()} onTurnOffSponsored={off} />)
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    fireEvent.click(screen.getByRole('button', { name: 'Turn off sponsored deals' }))
    expect(off).toHaveBeenCalledTimes(1)
  })
})
