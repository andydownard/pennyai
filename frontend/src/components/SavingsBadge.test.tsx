// FIX_LIST 46: the header shows one stable number, the available balance
// (proven money not yet paid). Offers on screen and accepted swaps never move it.

import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { SavingsBadge } from './SavingsBadge'

describe('SavingsBadge', () => {
  it('shows the available amount alone', () => {
    render(<SavingsBadge availableCents={400} onOpen={() => {}} />)
    const b = screen.getByRole('button', { name: 'View savings, $4.00 available' })
    expect(b).toHaveTextContent(/^\$4\.00$/)
  })
  it('shows $0.00 when nothing is available', () => {
    render(<SavingsBadge availableCents={0} onOpen={() => {}} />)
    expect(screen.getByRole('button')).toHaveTextContent('$0.00')
  })
  it('takes no offer or earned total: only the available balance', () => {
    // @ts-expect-error the old props are gone on purpose
    render(<SavingsBadge availableCents={0} potentialSavingsCents={1240} earningsTotalCents={570} onOpen={() => {}} />)
    expect(screen.getByRole('button')).toHaveTextContent('$0.00')
  })
  // Review #3: a balance that did not load is never shown as $0.00.
  it('shows a not-loaded state, not $0.00, when the balance failed to load', () => {
    render(<SavingsBadge availableCents={null} onOpen={() => {}} />)
    const b = screen.getByRole('button', { name: 'View savings, balance not loaded' })
    expect(b.textContent).not.toMatch(/\$0\.00/)
    expect(b).toHaveTextContent('Savings')
  })
  it('opens Savings on tap', () => {
    const onOpen = vi.fn()
    render(<SavingsBadge availableCents={0} onOpen={onOpen} />)
    fireEvent.click(screen.getByRole('button'))
    expect(onOpen).toHaveBeenCalledTimes(1)
  })
})
