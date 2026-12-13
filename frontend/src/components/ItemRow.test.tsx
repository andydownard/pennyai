// A brand swap's money is not in hand until the receipt proves the buy: the
// badge says "Up to $X back", never "Saved" (FIX_LIST 46).

import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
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
  it('says up to the amount back, never saved', () => {
    renderRow()
    expect(screen.getByText('Up to $1.50 back')).toBeInTheDocument()
    expect(screen.queryByText(/Sav/)).not.toBeInTheDocument()
  })

  it('shows no badge without savings', () => {
    renderRow({ swap_savings_cents: 0 })
    expect(screen.queryByText(/back/)).not.toBeInTheDocument()
  })
})
