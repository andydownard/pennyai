// A brand swap's savings are not in hand until the shopper buys it: the badge
// says "Saving", never "Saved".

import { describe, it, expect, vi } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import { ItemRow, type ListItem } from './ItemRow'

const item = {
  id: 1, name: 'Cereal', quantity: '1', checked: false, urgent: false,
  created_at: '2020-01-01T00:00:00Z', added_by_name: 'Andy', claimed_by_id: null,
  claimed_by_name: '', swap_savings_cents: 150, emoji: '',
} as unknown as ListItem

function renderRow(overrides: Partial<ListItem> = {}) {
  return render(
    <ItemRow
      item={{ ...item, ...overrides }} isNew={false} currentUserId="u1"
      onToggle={vi.fn()} onTap={vi.fn()} onDelete={vi.fn()} onLongPress={vi.fn()}
      onSwapAccept={vi.fn()} onSwapDecline={vi.fn()}
    />,
  )
}

describe('ItemRow swap badge', () => {
  it('says Saving, not Saved', () => {
    renderRow()
    expect(screen.getByText('Saving $1.50')).toBeInTheDocument()
    expect(screen.queryByText(/^Saved/)).not.toBeInTheDocument()
  })

  it('shows no badge without savings', () => {
    renderRow({ swap_savings_cents: 0 })
    expect(screen.queryByText(/Saving/)).not.toBeInTheDocument()
  })
})

// FIX_LIST row 52: iPhone has no vibration, so a check-off must show on screen.
describe('ItemRow check-off confirmation', () => {
  const props = {
    isNew: false, currentUserId: 'u1', onToggle: vi.fn(), onTap: vi.fn(), onDelete: vi.fn(),
    onLongPress: vi.fn(), onSwapAccept: vi.fn(), onSwapDecline: vi.fn(),
  }

  it('flashes a confirmation when the item becomes checked, then settles', () => {
    vi.useFakeTimers()
    const { rerender, container } = render(<ItemRow item={{ ...item, swap_savings_cents: 0 }} {...props} />)
    expect(container.querySelector('[data-just-checked]')).toBeNull()
    rerender(<ItemRow item={{ ...item, swap_savings_cents: 0, checked: true }} {...props} />)
    expect(container.querySelector('[data-just-checked]')).not.toBeNull()
    act(() => { vi.advanceTimersByTime(800) })
    expect(container.querySelector('[data-just-checked]')).toBeNull()
    vi.useRealTimers()
  })

  it('does not flash for an item that was already checked, or on uncheck', () => {
    const { rerender, container } = render(<ItemRow item={{ ...item, checked: true }} {...props} />)
    expect(container.querySelector('[data-just-checked]')).toBeNull()
    rerender(<ItemRow item={{ ...item, checked: false }} {...props} />)
    expect(container.querySelector('[data-just-checked]')).toBeNull()
  })
})
