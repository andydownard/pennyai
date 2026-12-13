import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { MoneyChip } from './MoneyChip'

describe('MoneyChip', () => {
  // A taken swap is money that may come back after the receipt, not money saved.
  it('shows a taken swap as plain text: up to the amount back', () => {
    render(<MoneyChip kind="taken" cents={50} />)
    expect(screen.getByText('Up to $0.50 back')).toBeInTheDocument()
    expect(screen.queryByText(/sav/i)).toBeNull()
    expect(screen.queryByRole('button')).toBeNull()
  })
  // FIX_LIST 13: before any tap the offer says it is sponsored, and by whom.
  it('makes an offer chip a Sponsored · Brand button that toggles', () => {
    const onToggle = vi.fn()
    render(<MoneyChip kind="offer" brand="Justin's" expanded={false} onToggle={onToggle} />)
    const b = screen.getByRole('button', { name: "Show the sponsored swap from Justin's" })
    expect(b).toHaveTextContent("Sponsored · Justin's")
    expect(b).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(b)
    expect(onToggle).toHaveBeenCalledTimes(1)
  })
})
