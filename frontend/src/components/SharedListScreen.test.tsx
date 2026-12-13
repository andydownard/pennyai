// The shared list view is read-only and collects nothing. Joining goes through
// the login screen; the invite waits in storage (see auth/pendingLinks).

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import { SharedListScreen } from './SharedListScreen'
import { track } from '../analytics'

vi.mock('../analytics', () => ({ track: vi.fn() }))

const data = {
  items: [{ name: 'Milk', quantity: 1, checked: false }],
  sharer_name: 'Tamika',
  expires_at: new Date(Date.now() + 3 * 3600_000).toISOString(),
  invite_code: 'INV42',
}

describe('SharedListScreen', () => {
  it('shows the list and one Join button, with no phone or code inputs', () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const onContinue = vi.fn()
    const { container } = render(
      <SharedListScreen sharedData={data} sharedLoading={false} sharedError={null} onContinue={onContinue} />,
    )
    expect(screen.getByText('Milk')).toBeInTheDocument()
    expect(container.querySelector('input')).toBeNull()

    screen.getByRole('button', { name: 'Join This List' }).click()
    expect(onContinue).toHaveBeenCalledTimes(1)
    expect(fetchMock).not.toHaveBeenCalled()
    vi.unstubAllGlobals()
  })

  it('offers Get Started when the link carries no invite', () => {
    const onContinue = vi.fn()
    render(
      <SharedListScreen sharedData={{ ...data, invite_code: undefined }} sharedLoading={false} sharedError={null} onContinue={onContinue} />,
    )
    screen.getByRole('button', { name: 'Get Started' }).click()
    expect(onContinue).toHaveBeenCalledTimes(1)
  })

  it('still offers a way forward on an expired link', () => {
    const onContinue = vi.fn()
    render(<SharedListScreen sharedData={null} sharedLoading={false} sharedError="expired" onContinue={onContinue} />)
    expect(screen.getByText('This link has expired')).toBeInTheDocument()
    screen.getAllByRole('button', { name: 'Get Started' })[0].click()
    expect(onContinue).toHaveBeenCalled()
  })
})

// The server shows the household invite only to a signed-in viewer. A signed-out
// visitor is told only that the list can be joined (can_join); the invite itself
// is asked for after sign-in. The words on this screen are the same either way.
describe('SharedListScreen offers the join when the list can be joined', () => {
  beforeEach(() => {
    vi.mocked(track).mockClear()
  })

  const shown = (extra: Record<string, unknown>) => ({ ...data, invite_code: undefined, ...extra })

  it('signed out, can_join alone: the join words and the Join This List button', () => {
    render(<SharedListScreen sharedData={shown({ can_join: true })} sharedLoading={false} sharedError={null} onContinue={vi.fn()} />)
    expect(screen.getByText("Join Tamika's shopping list. Sign in to get started.")).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Join This List' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Get Started' })).not.toBeInTheDocument()
  })

  it('signed out, invite_code alone (an older server): the same words and button', () => {
    render(<SharedListScreen sharedData={shown({ invite_code: 'INV42' })} sharedLoading={false} sharedError={null} onContinue={vi.fn()} />)
    expect(screen.getByText("Join Tamika's shopping list. Sign in to get started.")).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Join This List' })).toBeInTheDocument()
  })

  it('signed out, neither: Get Started and no promise of a join', () => {
    render(<SharedListScreen sharedData={shown({})} sharedLoading={false} sharedError={null} onContinue={vi.fn()} />)
    expect(screen.getByText('Sign in to Groflo to make your own shopping list.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Get Started' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Join This List' })).not.toBeInTheDocument()
    expect(screen.queryByText(/Join Tamika/)).not.toBeInTheDocument()
  })

  it('signed in, can_join: Join <name>\'s shopping list, without the sign-in sentence', () => {
    render(<SharedListScreen sharedData={shown({ can_join: true })} sharedLoading={false} sharedError={null} signedIn onContinue={vi.fn()} />)
    expect(screen.getByText("Join Tamika's shopping list.")).toBeInTheDocument()
    expect(screen.queryByText(/Sign in to get started/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Join This List' })).toBeInTheDocument()
  })

  it('names no one when the sharer has no name', () => {
    render(<SharedListScreen sharedData={shown({ can_join: true, sharer_name: '' })} sharedLoading={false} sharedError={null} onContinue={vi.fn()} />)
    expect(screen.getByText('Join this shopping list. Sign in to get started.')).toBeInTheDocument()
  })

  it('records the tap on Join This List, signed out or in, with no code or name', () => {
    const onContinue = vi.fn()
    const { unmount } = render(
      <SharedListScreen sharedData={shown({ can_join: true })} sharedLoading={false} sharedError={null} onContinue={onContinue} />,
    )
    screen.getByRole('button', { name: 'Join This List' }).click()
    expect(onContinue).toHaveBeenCalledTimes(1)
    expect(track).toHaveBeenCalledTimes(1)
    expect(track).toHaveBeenCalledWith('share_join_tapped', { signed_in: false })
    unmount()

    render(<SharedListScreen sharedData={shown({ can_join: true })} sharedLoading={false} sharedError={null} signedIn onContinue={onContinue} />)
    screen.getByRole('button', { name: 'Join This List' }).click()
    expect(track).toHaveBeenLastCalledWith('share_join_tapped', { signed_in: true })
    const sent = JSON.stringify(vi.mocked(track).mock.calls)
    expect(sent).not.toContain('INV42')
    expect(sent).not.toContain('Tamika')
  })

  it('records nothing for Get Started: that tap is not a join', () => {
    render(<SharedListScreen sharedData={shown({})} sharedLoading={false} sharedError={null} onContinue={vi.fn()} />)
    screen.getByRole('button', { name: 'Get Started' }).click()
    expect(track).not.toHaveBeenCalled()
  })
})
