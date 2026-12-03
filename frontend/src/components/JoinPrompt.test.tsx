// The join prompt asks before it moves anyone. These tests pin what it says,
// what it sends, and what it keeps when the network lets the person down.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { JoinPrompt } from './JoinPrompt'
import { JOIN_CODE_KEY } from '../auth/pendingLinks'
import { track } from '../analytics'

vi.mock('../analytics', () => ({ track: vi.fn() }))

const LEAVE_LINE = "You'll leave your current household. Your own items come with you."
const RETRY_MESSAGE = 'Could not join right now. Try again.'

function reply(status: number, body: unknown): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  localStorage.clear()
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
  vi.mocked(track).mockClear()
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

type Props = React.ComponentProps<typeof JoinPrompt>

function setup(props: Partial<Props> = {}) {
  const handlers = { onJoined: vi.fn(), onError: vi.fn(), onClose: vi.fn() }
  const utils = render(<JoinPrompt name="" code="ABC" inHousehold={false} {...handlers} {...props} />)
  const rerender = (next: Partial<Props>) =>
    utils.rerender(<JoinPrompt name="" code="ABC" inHousehold={false} {...handlers} {...props} {...next} />)
  return { ...handlers, ...utils, rerender }
}

const joinButton = () => screen.getByRole('button', { name: /^Shop together/ })
const declineButton = () => screen.getByRole('button', { name: /^(Start my own list|Keep my current list)$/ })
const sentBody = (call: number) => JSON.parse((fetchMock.mock.calls[call][1] as RequestInit).body as string)
const settle = () => act(async () => { await Promise.resolve() })

describe('JoinPrompt asks first', () => {
  it('sends nothing just by being shown', async () => {
    setup()
    await settle()
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('is a dialog named "Join shared list"', () => {
    setup()
    expect(screen.getByRole('dialog', { name: 'Join shared list' })).toBeInTheDocument()
  })
})

describe('the leave line', () => {
  it('warns, in these words, when the person already shares a household', () => {
    setup({ inHousehold: true })
    const line = screen.getByText(LEAVE_LINE)
    expect(line).toBeInTheDocument()
    expect(line).toHaveStyle({ color: 'var(--text)' })
    expect(screen.getByText(/leave your current household/)).toBeInTheDocument()
  })

  it('is absent when the person has no household to leave', () => {
    setup({ inHousehold: false })
    expect(screen.queryByText(/leave your current household/)).not.toBeInTheDocument()
  })

  it('is absent while the household is still being looked up', () => {
    setup({ inHousehold: undefined })
    expect(screen.queryByText(/leave your current household/)).not.toBeInTheDocument()
  })
})

describe('the decline button says what is true', () => {
  it('reads "Keep my current list" when the person would leave a household', () => {
    setup({ inHousehold: true })
    expect(screen.getByRole('button', { name: 'Keep my current list' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Start my own list' })).not.toBeInTheDocument()
  })

  it('reads "Start my own list" otherwise', () => {
    setup({ inHousehold: false })
    expect(screen.getByRole('button', { name: 'Start my own list' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Keep my current list' })).not.toBeInTheDocument()
  })

  it('closes the prompt and forgets the invite', () => {
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    const { onClose } = setup()
    fireEvent.click(declineButton())
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('confirm_leave is honest', () => {
  it('is sent only when the leave line was on screen', async () => {
    fetchMock.mockResolvedValue(reply(200, { success: true }))
    setup({ inHousehold: true })
    fireEvent.click(joinButton())
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1))
    expect(fetchMock.mock.calls[0][0]).toBe('/api/join')
    expect((fetchMock.mock.calls[0][1] as RequestInit).method).toBe('POST')
    expect(sentBody(0)).toEqual({ code: 'ABC', confirm_leave: true })
  })

  it('is left out when there was nothing to leave', async () => {
    fetchMock.mockResolvedValue(reply(200, { success: true }))
    setup({ inHousehold: false })
    fireEvent.click(joinButton())
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1))
    expect(sentBody(0)).toEqual({ code: 'ABC' })
  })

  it('on a 409 needs_confirm the dialog stays, shows the line, and the next tap confirms', async () => {
    fetchMock
      .mockResolvedValueOnce(reply(409, { error: 'You are in a household.', needs_confirm: true }))
      .mockResolvedValueOnce(reply(200, { success: true, penny_message: 'Welcome aboard!' }))
    const { onClose, onJoined, onError } = setup({ inHousehold: false })
    expect(screen.queryByText(LEAVE_LINE)).not.toBeInTheDocument()

    fireEvent.click(joinButton())
    await waitFor(() => expect(screen.getByText(LEAVE_LINE)).toBeInTheDocument())
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(sentBody(0)).toEqual({ code: 'ABC' })
    expect(onClose).not.toHaveBeenCalled()
    expect(onError).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Keep my current list' })).toBeInTheDocument()
    await waitFor(() => expect(joinButton()).toBeEnabled())

    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledTimes(1))
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(sentBody(1)).toEqual({ code: 'ABC', confirm_leave: true })
  })
})

describe('one tap, one request', () => {
  it('a double tap posts once', async () => {
    fetchMock.mockReturnValue(new Promise(() => {})) // never answers
    setup({ inHousehold: true })
    const button = joinButton()
    // Both taps land before React has re-rendered: only the in-flight guard can stop the second.
    act(() => {
      fireEvent.click(button)
      fireEvent.click(button)
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(sentBody(0)).toEqual({ code: 'ABC', confirm_leave: true })
  })

  it('shows the request is under way: both buttons are disabled while it is pending', async () => {
    fetchMock.mockReturnValue(new Promise(() => {}))
    setup()
    fireEvent.click(joinButton())
    await waitFor(() => expect(joinButton()).toBeDisabled())
    expect(joinButton()).toHaveAttribute('aria-disabled', 'true')
    // The request is already out: the person cannot decline it now.
    expect(declineButton()).toBeDisabled()
  })

  it('cannot be tapped until the household has been looked up', () => {
    const { rerender } = setup({ inHousehold: undefined })
    expect(joinButton()).toBeDisabled()
    expect(joinButton()).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(joinButton())
    expect(fetchMock).not.toHaveBeenCalled()

    rerender({ inHousehold: true })
    expect(joinButton()).toBeEnabled()
    expect(screen.getByText(LEAVE_LINE)).toBeInTheDocument()
  })
})

describe('a failure that may pass keeps the invite and the dialog', () => {
  it.each([
    ['a 503', () => fetchMock.mockResolvedValueOnce(reply(503, { error: 'Service unavailable' }))],
    ['a 500', () => fetchMock.mockResolvedValueOnce(reply(500, null))],
    ['a 429', () => fetchMock.mockResolvedValueOnce(reply(429, { error: 'Slow down' }))],
    ['a network error', () => fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'))],
  ])('%s: dialog open, button back, code kept, person told', async (_label, arrange) => {
    arrange()
    fetchMock.mockResolvedValue(reply(200, { success: true, penny_message: 'Welcome aboard!' }))
    const { onClose, onError, onJoined } = setup()

    fireEvent.click(joinButton())
    await waitFor(() => expect(onError).toHaveBeenCalledWith(RETRY_MESSAGE))

    expect(onClose).not.toHaveBeenCalled()
    expect(onJoined).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog', { name: 'Join shared list' })).toBeInTheDocument()
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('ABC')
    // The message is in the dialog too, where the person is looking.
    expect(screen.getByRole('alert')).toHaveTextContent(RETRY_MESSAGE)
    await waitFor(() => expect(joinButton()).toBeEnabled())

    // The second tap posts again, and this time it works.
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledTimes(1))
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
  })

  it('declining afterwards forgets the invite', async () => {
    fetchMock.mockResolvedValueOnce(reply(503, null))
    const { onClose, onError } = setup()
    fireEvent.click(joinButton())
    await waitFor(() => expect(onError).toHaveBeenCalled())
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('ABC')

    fireEvent.click(declineButton())
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
  })

  it('a request that never answers is given up after 15 seconds and counts as a network error', async () => {
    vi.useFakeTimers()
    fetchMock.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => {
      init.signal?.addEventListener('abort', () => reject(new DOMException('The operation was aborted.', 'AbortError')))
    }))
    const { onError, onClose } = setup()
    fireEvent.click(joinButton())
    expect(joinButton()).toBeDisabled()

    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })

    expect(onError).toHaveBeenCalledWith(RETRY_MESSAGE)
    expect(onClose).not.toHaveBeenCalled()
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('ABC')
    expect(joinButton()).toBeEnabled()
  })
})

describe('a failure that will not pass closes the prompt and says why', () => {
  it.each([
    [404, "That invite code doesn't look right. Please check and try again."],
    [410, 'This invite has already been used.'],
    [400, "You can't join your own household."],
  ])('%i shows the server\'s own words, closes, and leaves no code behind', async (status, error) => {
    fetchMock.mockResolvedValueOnce(reply(status, { error }))
    const { onClose, onError, onJoined } = setup({ inHousehold: true })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(onError).toHaveBeenCalledWith(error)
    expect(onJoined).not.toHaveBeenCalled()
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
  })

  it('falls back to a plain sentence when the server sent none', async () => {
    fetchMock.mockResolvedValueOnce(reply(410, null))
    const { onClose, onError } = setup()
    fireEvent.click(joinButton())
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(onError).toHaveBeenCalledWith('Could not join — the invite may have expired')
  })
})

describe('what Penny says after a join', () => {
  it('uses the server\'s own line', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, { success: true, penny_message: 'Welcome aboard, Sam! You\'re all sharing one list now.' }))
    const { onJoined, onClose } = setup()
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledTimes(1))
    expect(onJoined).toHaveBeenCalledWith("Welcome aboard, Sam! You're all sharing one list now.")
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
  })

  it('tells the truth when the person was already in this household', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, { message: "You're already in this household." }))
    const { onJoined } = setup({ inHousehold: true })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledTimes(1))
    expect(onJoined).toHaveBeenCalledWith("You're already in this household.")
    expect(onJoined).not.toHaveBeenCalledWith('You joined the shared list!')
  })

  it('falls back to a plain sentence when the server said nothing usable', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, null))
    const { onJoined } = setup()
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledWith('You joined the shared list!'))
  })

  it('names the sharer in the fallback when it knows who it is', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, {}))
    const { onJoined } = setup({ name: 'Sam' })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalledWith("You joined Sam's list!"))
  })

  it('adds the server\'s warning only when the leave line was shown first', async () => {
    const warning = 'You left your previous household to join this one.'
    fetchMock.mockResolvedValue(reply(200, { success: true, penny_message: 'Welcome aboard!', warning }))

    const leaver = setup({ inHousehold: true })
    fireEvent.click(joinButton())
    await waitFor(() => expect(leaver.onJoined).toHaveBeenCalledTimes(1))
    expect(leaver.onJoined.mock.calls[0][0]).toContain('Welcome aboard!')
    expect(leaver.onJoined.mock.calls[0][0]).toContain('left your previous household')
    leaver.unmount()

    // A solo joiner gets the same warning from the server; it would mislead, so it stays out.
    const solo = setup({ inHousehold: false })
    fireEvent.click(joinButton())
    await waitFor(() => expect(solo.onJoined).toHaveBeenCalledTimes(1))
    expect(solo.onJoined.mock.calls[0][0]).toBe('Welcome aboard!')
    expect(solo.onJoined.mock.calls[0][0]).not.toContain('left your previous household')
  })
})

describe('tap targets', () => {
  it('both buttons are at least 48px high, at any text size', () => {
    setup({ inHousehold: true })
    expect(joinButton().style.minHeight).toBe('48px')
    expect(declineButton().style.minHeight).toBe('48px')
  })
})

describe('measurement', () => {
  it('records that the prompt was shown, once, when it knows whether the person is in a household', () => {
    const { rerender } = setup({ inHousehold: undefined, source: 'join_link' })
    expect(track).not.toHaveBeenCalled()
    rerender({ inHousehold: true })
    expect(track).toHaveBeenCalledTimes(1)
    expect(track).toHaveBeenCalledWith('join_prompt_shown', { source: 'join_link', in_household: true })
    rerender({ inHousehold: true })
    expect(track).toHaveBeenCalledTimes(1)
  })

  it('records a confirmed join, with the source', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, { success: true }))
    const { onJoined } = setup({ inHousehold: false, source: 'share_link', name: 'Tamika' })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalled())
    expect(track).toHaveBeenCalledWith('join_confirmed', { source: 'share_link', in_household: false })
  })

  it('records a decline', () => {
    setup({ inHousehold: true, source: 'join_link' })
    fireEvent.click(declineButton())
    expect(track).toHaveBeenCalledWith('join_declined', { source: 'join_link', in_household: true })
  })

  it('records a failure with its status, and a network error as status 0', async () => {
    fetchMock
      .mockResolvedValueOnce(reply(503, null))
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const { onError } = setup({ source: 'join_link' })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onError).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(joinButton()).toBeEnabled())
    fireEvent.click(joinButton())
    await waitFor(() => expect(onError).toHaveBeenCalledTimes(2))
    expect(track).toHaveBeenCalledWith('join_failed', { source: 'join_link', in_household: false, status: 503 })
    expect(track).toHaveBeenCalledWith('join_failed', { source: 'join_link', in_household: false, status: 0 })
  })

  it('never puts the invite code or a name in an event', async () => {
    fetchMock.mockResolvedValueOnce(reply(200, { success: true, penny_message: 'Welcome aboard, Tamika!' }))
    const { onJoined } = setup({ inHousehold: true, source: 'share_link', name: 'Tamika', code: 'SECRETCODE' })
    fireEvent.click(joinButton())
    await waitFor(() => expect(onJoined).toHaveBeenCalled())
    const sent = JSON.stringify(vi.mocked(track).mock.calls)
    expect(vi.mocked(track).mock.calls.length).toBeGreaterThan(0)
    expect(sent).not.toContain('SECRETCODE')
    expect(sent).not.toContain('Tamika')
  })
})
