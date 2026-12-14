// The invite sheet's QR code carries the household join link. Minting a link is
// a server mutation (an invites row, counted against the daily invite limit), so
// the sheet mints once when it opens, the button reuses that link, and a second
// open or tap while the first request is in flight sends nothing new.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))

import { fetchAPI, fetchAction } from '../api'
import { useSettingsState } from './useSettingsState'

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)
const LINK = 'https://x/join/abc'

function setup() {
  const opts = { screen: 'home', currentUserId: 'user-1', showToast: vi.fn(), onEarningsTotalCents: vi.fn(), onOnboardingFlags: vi.fn() }
  const hook = renderHook(() => useSettingsState(opts as never))
  return { opts, ...hook }
}

function inviteCalls() {
  return api.mock.calls.filter(c => c[0] === '/api/settings/invite')
}

beforeEach(() => {
  api.mockReset(); action.mockReset(); action.mockResolvedValue({ ok: true, status: 200 })
  delete (navigator as { share?: unknown }).share
  delete (navigator as { clipboard?: unknown }).clipboard
})
afterEach(() => { vi.restoreAllMocks() })

describe('invite sheet mints the join link once', () => {
  it('opening the sheet mints one invite and exposes its link', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    const r = setup()
    expect(r.result.current.inviteLink).toBeNull()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    expect(r.result.current.showInviteSheet).toBe(true)
    expect(inviteCalls()).toHaveLength(1)
    expect(inviteCalls()[0][1]).toEqual(expect.objectContaining({ method: 'POST' }))
  })

  it('opening twice while the first mint is pending sends one POST', async () => {
    let resolve: (v: unknown) => void = () => {}
    api.mockImplementation((() => new Promise(res => { resolve = res })) as never)
    const r = setup()
    act(() => { r.result.current.handleOpenInviteSheet() })
    act(() => { r.result.current.handleOpenInviteSheet() })
    expect(inviteCalls()).toHaveLength(1)
    await act(async () => { resolve({ link: LINK }) })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    expect(inviteCalls()).toHaveLength(1)
  })

  it('reopening the sheet after closing it without sharing reuses the link', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    act(() => r.result.current.setShowInviteSheet(false))
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    expect(r.result.current.inviteLink).toBe(LINK)
    expect(inviteCalls()).toHaveLength(1)
  })

  it('re-renders do not mint', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    r.rerender(); r.rerender(); r.rerender()
    expect(inviteCalls()).toHaveLength(1)
  })

  it('the button copies the minted link with no second POST, then forgets the used link', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    await act(async () => { await r.result.current.handleShareInviteLink() })
    expect(writeText).toHaveBeenCalledWith(LINK)
    expect(inviteCalls()).toHaveLength(1)
    expect(r.result.current.showInviteSheet).toBe(false)
    // The link has been handed out; the next sheet gets a fresh one.
    expect(r.result.current.inviteLink).toBeNull()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    expect(inviteCalls()).toHaveLength(2)
  })

  it('tapping the button while the open-time mint is pending waits for it: one POST', async () => {
    let resolve: (v: unknown) => void = () => {}
    api.mockImplementation((() => new Promise(res => { resolve = res })) as never)
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    const r = setup()
    act(() => { r.result.current.handleOpenInviteSheet() })
    let shared: Promise<void> = Promise.resolve()
    act(() => { shared = r.result.current.handleShareInviteLink() })
    expect(inviteCalls()).toHaveLength(1)
    await act(async () => { resolve({ link: LINK }); await shared })
    expect(writeText).toHaveBeenCalledWith(LINK)
    expect(inviteCalls()).toHaveLength(1)
  })

  // PR 167 review #4: the open sheet covers Penny's toasts, so a failed mint says why inside the
  // sheet (inviteError) rather than in a toast no one can see.
  it('negative: a failed mint leaves no link, keeps the sheet open, and says why inside it', async () => {
    api.mockResolvedValue(null as never)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLoading).toBe(false))
    expect(r.result.current.inviteLink).toBeNull()
    expect(r.result.current.showInviteSheet).toBe(true)
    expect(r.result.current.inviteError).toBe("Couldn't create invite link — please try again")
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('negative: a thrown mint leaves no link and says the connection failed inside the sheet', async () => {
    api.mockRejectedValue(new Error('x'))
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLoading).toBe(false))
    expect(r.result.current.inviteLink).toBeNull()
    expect(r.result.current.showInviteSheet).toBe(true)
    expect(r.result.current.inviteError).toContain("Couldn't connect")
    expect(r.opts.showToast).not.toHaveBeenCalled()
  })

  it('trying again after a failed mint clears the reason and shows the link', async () => {
    api.mockResolvedValueOnce(null as never)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteError).not.toBeNull())
    api.mockResolvedValueOnce({ link: LINK } as never)
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    expect(r.result.current.inviteError).toBeNull()
    expect(inviteCalls()).toHaveLength(2)
  })
  it('a second tap while the share sheet is up does not share or mint again', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    let finish: () => void = () => {}
    const share = vi.fn().mockImplementation(() => new Promise<void>(res => { finish = res }))
    Object.defineProperty(navigator, 'share', { value: share, configurable: true })
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    let first: Promise<void> = Promise.resolve()
    await act(async () => { first = r.result.current.handleShareInviteLink() })
    expect(r.result.current.inviteLoading).toBe(true)
    await act(async () => { await r.result.current.handleShareInviteLink() })
    expect(share).toHaveBeenCalledTimes(1)
    await act(async () => { finish(); await first })
    expect(inviteCalls()).toHaveLength(1)
    expect(r.result.current.inviteLoading).toBe(false)
    expect(r.result.current.showInviteSheet).toBe(false)
  })

  it('a link kept longer than a day is not shown again: the next open mints a fresh one', async () => {
    const now = vi.spyOn(Date, 'now').mockReturnValue(1_000_000)
    api.mockResolvedValueOnce({ link: LINK } as never).mockResolvedValueOnce({ link: 'https://x/join/def' } as never)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    act(() => r.result.current.setShowInviteSheet(false))
    now.mockReturnValue(1_000_000 + 25 * 60 * 60 * 1000)
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe('https://x/join/def'))
    expect(inviteCalls()).toHaveLength(2)
  })
})

describe('the kept invite link belongs to the person who minted it', () => {
  function setupAs(user: string | null) {
    const opts = { screen: 'home', showToast: vi.fn(), onEarningsTotalCents: vi.fn(), onOnboardingFlags: vi.fn() }
    return renderHook((p: { currentUserId: string | null }) => useSettingsState({ ...opts, currentUserId: p.currentUserId } as never), { initialProps: { currentUserId: user } })
  }

  it('another person signed in on the same page never sees the previous join link', async () => {
    api.mockResolvedValueOnce({ link: LINK } as never).mockResolvedValueOnce({ link: 'https://x/join/bea' } as never)
    const r = setupAs('user-sam')
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    act(() => r.result.current.setShowInviteSheet(false))
    r.rerender({ currentUserId: 'user-bea' })
    expect(r.result.current.inviteLink).toBeNull()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe('https://x/join/bea'))
    expect(inviteCalls()).toHaveLength(2)
  })

  it('the button never shares the previous person\'s link', async () => {
    api.mockResolvedValueOnce({ link: LINK } as never).mockResolvedValueOnce({ link: 'https://x/join/bea' } as never)
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    const r = setupAs('user-sam')
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    r.rerender({ currentUserId: 'user-bea' })
    await act(async () => { await r.result.current.handleShareInviteLink() })
    expect(writeText).toHaveBeenCalledWith('https://x/join/bea')
    expect(writeText).not.toHaveBeenCalledWith(LINK)
  })

  it('a mint that finishes after the person changed is not kept', async () => {
    let resolve: (v: unknown) => void = () => {}
    api.mockImplementationOnce((() => new Promise(res => { resolve = res })) as never)
    const r = setupAs('user-sam')
    act(() => { r.result.current.handleOpenInviteSheet() })
    r.rerender({ currentUserId: 'user-bea' })
    await act(async () => { resolve({ link: LINK }) })
    expect(r.result.current.inviteLink).toBeNull()
  })

  it("the previous person's mint ending late does not end the next person's: the button joins it, one POST each", async () => {
    const resolves: ((v: unknown) => void)[] = []
    api.mockImplementation((() => new Promise(res => { resolves.push(res) })) as never)
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    const r = setupAs('user-sam')
    act(() => { r.result.current.handleOpenInviteSheet() })
    r.rerender({ currentUserId: 'user-bea' })
    act(() => { r.result.current.handleOpenInviteSheet() })
    expect(inviteCalls()).toHaveLength(2)

    await act(async () => { resolves[0]({ link: LINK }) })
    expect(r.result.current.inviteLoading).toBe(true)
    let shared: Promise<void> = Promise.resolve()
    act(() => { shared = r.result.current.handleShareInviteLink() })
    expect(inviteCalls()).toHaveLength(2)
    await act(async () => { resolves[1]({ link: 'https://x/join/bea' }); await shared })
    expect(writeText).toHaveBeenCalledWith('https://x/join/bea')
    expect(writeText).not.toHaveBeenCalledWith(LINK)
  })
})

// Handing the link out: the share sheet, then the clipboard, then a prompt to
// copy it by hand. A link is never handed out twice, and never when none was made.
describe('handing the invite link out', () => {
  const LINK2 = 'https://x/join/def'
  const withShare = (share: (data: ShareData) => Promise<void>) =>
    Object.defineProperty(navigator, 'share', { value: vi.fn(share), configurable: true }).share as ReturnType<typeof vi.fn>
  const withClipboard = (writeText: (text: string) => Promise<void>) =>
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn(writeText) }, configurable: true }).clipboard.writeText as ReturnType<typeof vi.fn>

  it('says it is working while the link is being made, and stops when it is ready', async () => {
    let resolve: (v: unknown) => void = () => {}
    api.mockImplementationOnce((() => new Promise(res => { resolve = res })) as never)
    const r = setup()
    act(() => { r.result.current.handleOpenInviteSheet() })
    expect(r.result.current.inviteLoading).toBe(true)
    await act(async () => { resolve({ link: LINK }) })
    expect(r.result.current.inviteLoading).toBe(false)
    expect(r.result.current.inviteLink).toBe(LINK)
  })

  it('when no link can be made, Share hands out nothing and the sheet stays open saying why', async () => {
    api.mockResolvedValue(null as never)
    const share = withShare(async () => {})
    const writeText = withClipboard(async () => {})
    const prompt = vi.spyOn(window, 'prompt').mockReturnValue(null)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await act(async () => { await r.result.current.handleShareInviteLink() })

    expect(share).not.toHaveBeenCalled()
    expect(writeText).not.toHaveBeenCalled()
    expect(prompt).not.toHaveBeenCalled()
    expect(r.result.current.showInviteSheet).toBe(true)
    expect(r.result.current.inviteError).toContain("Couldn't create invite link")
    expect(r.result.current.inviteLoading).toBe(false)
  })

  it('the share sheet hands the link out once: the sheet closes and the next open makes a new link', async () => {
    api.mockResolvedValueOnce({ link: LINK } as never).mockResolvedValueOnce({ link: LINK2 } as never)
    const share = withShare(async () => {})
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    await act(async () => { await r.result.current.handleShareInviteLink() })

    expect(share).toHaveBeenCalledWith({ title: 'Join my Groflo list', text: `Join our household shopping list on Groflo! ${LINK}`, url: LINK })
    expect(r.result.current.showInviteSheet).toBe(false)
    expect(r.result.current.inviteLink).toBeNull()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK2))
    expect(inviteCalls()).toHaveLength(2)
  })

  it('a share sheet that fails or is dismissed still gets the link to the shopper, on the clipboard', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    withShare(async () => { throw new DOMException('Share canceled', 'AbortError') })
    const writeText = withClipboard(async () => {})
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    await act(async () => { await r.result.current.handleShareInviteLink() })

    expect(writeText).toHaveBeenCalledWith(LINK)
    expect(r.opts.showToast).toHaveBeenCalledWith('Invite link copied!')
    expect(r.result.current.showInviteSheet).toBe(false)
  })

  it('when the clipboard is refused, the link is offered to copy by hand, and nothing says it was copied', async () => {
    api.mockResolvedValue({ link: LINK } as never)
    withClipboard(async () => { throw new DOMException('Denied', 'NotAllowedError') })
    const prompt = vi.spyOn(window, 'prompt').mockReturnValue(null)
    const r = setup()
    await act(async () => { r.result.current.handleOpenInviteSheet() })
    await waitFor(() => expect(r.result.current.inviteLink).toBe(LINK))
    await act(async () => { await r.result.current.handleShareInviteLink() })

    expect(prompt).toHaveBeenCalledWith('Copy this invite link', LINK)
    expect(r.opts.showToast).not.toHaveBeenCalledWith('Invite link copied!')
  })
})
