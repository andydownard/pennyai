import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect } from 'vitest'
import Home from '../pages/Home'

// Owner decision 2026-11-05: the 30% revenue share to users is removed. No copy
// promises users a share of brand revenue, and the graphic that did is gone.

function renderHome() {
  return render(
    <MemoryRouter>
      <Home />
    </MemoryRouter>
  )
}

describe('Home promises no share of brand revenue', () => {
  it('shows none of the four earn-flow figures', () => {
    renderHome()
    const text = document.body.textContent || ''
    expect(text).not.toMatch(/30%/)
    expect(text).not.toMatch(/\$140/)
    expect(text).not.toMatch(/Goes back to you/)
    expect(text).not.toMatch(/Extra earnings/)
  })

  it('shows no revenue share or profit share in any wording', () => {
    renderHome()
    const text = document.body.textContent || ''
    expect(text).not.toMatch(/revenue share/i)
    expect(text).not.toMatch(/share in the profits/i)
    expect(text).not.toMatch(/Brands spend to reach your household/)
  })

  it('renders none of the earn-flow elements', () => {
    renderHome()
    for (const cls of ['earn-flow', 'earn-step', 'earn-arrow', 'earn-amount', 'earn-label']) {
      expect(document.querySelector(`.${cls}`), `.${cls} is still rendered`).toBeNull()
    }
  })
})

describe('Home keeps the sections around the removed graphic', () => {
  it('keeps the How You Save section: label, heading and subtitle', () => {
    renderHome()
    expect(screen.getByText('How You Save')).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: 'Brands pay. You save.' })).toBeInTheDocument()
    expect(screen.getByText(/^Brands spend money to reach grocery shoppers\./)).toBeInTheDocument()
  })

  it('keeps the How You Save section in the page', () => {
    renderHome()
    const section = document.querySelector('.how-you-earn')
    expect(section).toBeInTheDocument()
    expect(within(section as HTMLElement).getByText('How You Save')).toBeInTheDocument()
  })

  it('keeps the Share & Earn section (referral messaging is not hidden)', () => {
    renderHome()
    const share = document.getElementById('share')
    expect(share).toBeInTheDocument()
    expect(within(share as HTMLElement).getByText('Share & Earn')).toBeInTheDocument()
    expect(within(share as HTMLElement).getByText('Create invite link')).toBeInTheDocument()
  })
})
