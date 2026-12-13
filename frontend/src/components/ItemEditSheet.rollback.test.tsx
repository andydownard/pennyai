// The item sheet shows what the list holds. It never patches its own copy after
// a claim or urgent change: the list makes the optimistic change and rolls it
// back when the request fails, and the sheet follows its item prop. A failed
// change must not look saved in the sheet.

import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { ItemEditSheet } from './ItemEditSheet'
import { type ListItem } from './ItemRow'

const base = {
  id: 7, name: 'Whole milk', quantity: '1', checked: false, urgent: false,
  created_at: '2020-01-01T00:00:00Z', added_by_name: 'Andy', claimed_by_id: null,
  claimed_by_name: '', swap_savings_cents: 0, emoji: '🥛',
} as unknown as ListItem

const form = { name: 'Whole milk', brand: 'Horizon', dept: 'Dairy & Eggs', size: '1 gal', qty: 1, notes: '' }

function makeProps(item: ListItem) {
  return {
    item, editForm: form, setEditForm: vi.fn(),
    displayBrand: 'Horizon', setDisplayBrand: vi.fn(), editLoading: false,
    currentUserId: 'user-1', itemHistory: [], onSave: vi.fn(), onDelete: vi.fn(), onClose: vi.fn(),
    onUrgentToggle: vi.fn(), onClaim: vi.fn(), setSelectedItem: vi.fn(), openConfirmModal: vi.fn(),
    listStyles: { overlay: {}, floatingInput: {}, floatingSelect: {}, sheetRow: {}, sheetButton: {}, sheetDeleteBtn: {} },
    ToggleSwitch: ({ onChange }: { onChange: () => void }) => <button role="switch" aria-label="Claim this item" onClick={onChange} />,
    QuantityControl: () => <span>qty</span>,
  }
}

type Props = React.ComponentProps<typeof ItemEditSheet>

describe('ItemEditSheet claim follows the list', () => {
  it('flipping the claim calls onClaim once and does not patch a private copy', () => {
    const p = makeProps(base)
    render(<ItemEditSheet {...(p as unknown as Props)} />)
    fireEvent.click(screen.getByRole('switch', { name: 'Claim this item' }))
    expect(p.onClaim).toHaveBeenCalledTimes(1)
    expect(p.onClaim).toHaveBeenCalledWith(7)
    expect(p.setSelectedItem).not.toHaveBeenCalled()
    // Until the list changes the item, the sheet still shows it unclaimed.
    expect(screen.getByText("I'll get it")).toBeInTheDocument()
  })

  it('shows the claim when the list claims it, and drops it when the list rolls back', () => {
    const p = makeProps(base)
    const { rerender } = render(<ItemEditSheet {...(p as unknown as Props)} />)
    rerender(<ItemEditSheet {...({ ...p, item: { ...base, claimed_by_id: 'user-1', claimed_by_name: 'Me' } } as unknown as Props)} />)
    expect(screen.getByText("You're getting this")).toBeInTheDocument()
    rerender(<ItemEditSheet {...({ ...p, item: base } as unknown as Props)} />)
    expect(screen.getByText("I'll get it")).toBeInTheDocument()
  })
})

describe('ItemEditSheet urgent follows the list', () => {
  it('choosing Urgent calls onUrgentToggle once and does not patch a private copy', () => {
    const p = makeProps(base)
    render(<ItemEditSheet {...(p as unknown as Props)} />)
    fireEvent.change(screen.getByRole('combobox', { name: 'Priority' }), { target: { value: 'urgent' } })
    expect(p.onUrgentToggle).toHaveBeenCalledTimes(1)
    expect(p.onUrgentToggle).toHaveBeenCalledWith(7)
    expect(p.setSelectedItem).not.toHaveBeenCalled()
  })

  it('shows Urgent when the list marks it, and Normal when the list rolls back', () => {
    const p = makeProps(base)
    const { rerender } = render(<ItemEditSheet {...(p as unknown as Props)} />)
    rerender(<ItemEditSheet {...({ ...p, item: { ...base, urgent: true } } as unknown as Props)} />)
    expect(screen.getByRole('combobox', { name: 'Priority' })).toHaveValue('urgent')
    rerender(<ItemEditSheet {...({ ...p, item: base } as unknown as Props)} />)
    expect(screen.getByRole('combobox', { name: 'Priority' })).toHaveValue('normal')
  })
})
