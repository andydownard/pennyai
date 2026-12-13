// The sign-in screen's footer links. They were dimmed with opacity (0.7 on the
// Groflo line, 0.6 on Privacy and Terms), which took --text-secondary (#525252 on
// #F7F6F3, 7.2:1) down to 3.5:1 and 2.8:1, under the 4.5:1 that WCAG AA asks of
// small text. Dimming went; the Privacy and Terms links are underlined so they
// read as links without leaning on colour.

import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { LegalLinks } from './LegalLinks'

describe('LegalLinks', () => {
  it('dims nothing it renders', () => {
    const { container } = render(<LegalLinks />)
    const all = Array.from(container.querySelectorAll<HTMLElement>('*'))
    // The footer has the Groflo link, its bold word, the Privacy/Terms line and its two links.
    expect(all.length).toBeGreaterThanOrEqual(5)
    for (const el of all) {
      expect(el.style.opacity, `<${el.tagName.toLowerCase()}> "${el.textContent}"`).toBe('')
    }
  })

  it('underlines the Privacy and Terms links', () => {
    render(<LegalLinks />)
    expect(screen.getByRole('link', { name: 'Privacy' })).toHaveStyle({ textDecoration: 'underline' })
    expect(screen.getByRole('link', { name: 'Terms' })).toHaveStyle({ textDecoration: 'underline' })
  })

  it('keeps the text colour token on every link, so contrast comes from the token and not from fading', () => {
    render(<LegalLinks />)
    for (const name of ['Privacy', 'Terms', 'Penny by Groflo']) {
      expect(screen.getByRole('link', { name }).getAttribute('style')).toContain('color: var(--text-secondary)')
    }
  })

  it('keeps each link pointing where it did, in a new tab, with the safe rel', () => {
    render(<LegalLinks />)
    const expected: Record<string, string> = {
      'Penny by Groflo': 'https://groflo.io',
      Privacy: '/privacy',
      Terms: '/terms',
    }
    for (const [name, href] of Object.entries(expected)) {
      const link = screen.getByRole('link', { name })
      expect(link).toHaveAttribute('href', href)
      expect(link).toHaveAttribute('target', '_blank')
      expect(link.getAttribute('rel')).toMatch(/noopener/)
      expect(link.getAttribute('rel')).toMatch(/noreferrer/)
    }
    expect(screen.getAllByRole('link')).toHaveLength(3)
  })
})
