import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent, within } from '@testing-library/react'
import { NavMenu, AvatarMenuButton } from './NavMenu'

function renderMenu(over: Partial<React.ComponentProps<typeof NavMenu>> = {}) {
  const props = {
    open: true, active: 'home' as const, isAdmin: false, userId: 'u7',
    initials: 'TJ', displayName: 'Tamika Jones',
    onNavigate: vi.fn(), onLogout: vi.fn(), onClose: vi.fn(), ...over,
  }
  render(<NavMenu {...props} />)
  return props
}

describe('AvatarMenuButton', () => {
  it('is an accessible menu button showing initials when the photo 404s', () => {
    render(<AvatarMenuButton onClick={vi.fn()} expanded={false} userId="u7" initials="TJ" />)
    const btn = screen.getByRole('button', { name: 'Open menu' })
    expect(btn).toHaveAttribute('aria-haspopup', 'true')
    expect(btn).toHaveAttribute('aria-expanded', 'false')
    const img = btn.querySelector('img')!
    expect(img).toHaveStyle({ opacity: '0' })
    fireEvent.error(img)
    expect(btn.querySelector('img')).toBeNull()
    expect(btn).toHaveTextContent('TJ')
  })

  it('shows the photo once it loads', () => {
    render(<AvatarMenuButton onClick={vi.fn()} expanded userId="u7" initials="TJ" />)
    const img = screen.getByRole('button', { name: 'Open menu' }).querySelector('img')!
    expect(img.getAttribute('src')).toMatch(/^\/api\/avatar\/u7\?v=/)
    fireEvent.load(img)
    expect(img).toHaveStyle({ opacity: '1' })
  })

  it('falls back to a person glyph with no name', () => {
    render(<AvatarMenuButton onClick={vi.fn()} expanded={false} userId={null} initials="" />)
    expect(screen.getByRole('button', { name: 'Open menu' }).querySelector('svg')).not.toBeNull()
  })
})

describe('NavMenu', () => {
  it('puts Profile first and Sign out last', () => {
    renderMenu({ isAdmin: true, email: 'tamika@example.com' })
    const labels = within(screen.getByRole('navigation')).getAllByRole('button').map(b => b.textContent || '')
    expect(labels[0]).toContain('Tamika Jones')
    expect(labels[0]).toContain('tamika@example.com')
    expect(labels.slice(1, -1)).toEqual(['Shopping List', 'My Lists', 'Share', 'Settings', 'Dashboard'])
    expect(labels[labels.length - 1]).toBe('Sign out')
  })

  // Household invite, members and Leave live on Share & Earn (decision 2026-12-13).
  it('opens Share & Earn from Share', () => {
    const p = renderMenu()
    fireEvent.click(within(screen.getByRole('navigation')).getByRole('button', { name: 'Share' }))
    expect(p.onNavigate).toHaveBeenCalledWith('settings-share')
  })

  it('opens Settings, where Penny\'s settings live', () => {
    const p = renderMenu()
    fireEvent.click(within(screen.getByRole('navigation')).getByRole('button', { name: 'Settings' }))
    expect(p.onNavigate).toHaveBeenCalledWith('settings')
  })

  it('has no Penny item; her settings live in Settings', () => {
    renderMenu({ isAdmin: false })
    const nav = within(screen.getByRole('navigation'))
    expect(nav.queryByRole('button', { name: 'Penny' })).not.toBeInTheDocument()
    expect(nav.queryByAltText('Penny')).not.toBeInTheDocument()
  })

  it('calls the logout handler once', () => {
    const p = renderMenu()
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }))
    expect(p.onLogout).toHaveBeenCalledTimes(1)
    expect(p.onClose).toHaveBeenCalledTimes(1)
  })
})

describe('NavMenu brand portal link', () => {
  it('is hidden when no brand portal URL is configured', () => {
    renderMenu()
    expect(screen.queryByText('For Brands')).toBeNull()
    expect(screen.getByRole('button', { name: /sign out/i })).toBeInTheDocument()
  })
})

describe('NavMenu header and items', () => {
  it('has no Groflo brand header and no Share & Earn item', () => {
    renderMenu()
    expect(screen.queryByText('Groflo')).toBeNull()
    expect(screen.queryByText(/Share & Earn/)).toBeNull()
  })

  it('falls back to "Profile" when the user has no name', () => {
    renderMenu({ displayName: '', email: '' })
    const first = within(screen.getByRole('navigation')).getAllByRole('button')[0]
    expect(first.textContent).toContain('Profile')
    expect(first).toHaveAccessibleName('Profile')
  })
})

describe('NavMenu profile row', () => {
  it('tells screen readers the name row opens Profile', () => {
    const p = renderMenu({ email: 'tamika@example.com' })
    fireEvent.click(screen.getByRole('button', { name: 'Profile, Tamika Jones' }))
    expect(p.onNavigate).toHaveBeenCalledWith('profile')
    expect(p.onClose).toHaveBeenCalledTimes(1)
  })

  it('shows an arrow that screen readers skip', () => {
    renderMenu()
    const row = screen.getByRole('button', { name: 'Profile, Tamika Jones' })
    const arrow = row.querySelector('[data-testid="profile-arrow"]')
    expect(arrow).not.toBeNull()
    expect(arrow).toHaveAttribute('aria-hidden', 'true')
  })

  it('keeps a long name truncating beside the arrow', () => {
    renderMenu({ displayName: 'Tamika Alexandria Jones-Washington', email: 'tamika.alexandria.jones@example.com' })
    const row = screen.getByRole('button', { name: /^Profile, / })
    const text = row.querySelector('[data-testid="profile-text"]') as HTMLElement
    expect(text).toHaveStyle({ flex: '1', minWidth: '0' })
  })
})
