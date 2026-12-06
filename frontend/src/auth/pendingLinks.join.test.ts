// A household invite is offered, never redeemed behind the person's back.
//
// FE-4: a /join/<code> link becomes the join prompt on landing; the referral
// claim is a pure function that keeps its code on a retryable failure; sign-out
// clears what a signed-out visitor left waiting, so the next person to sign in
// on a shared device is not offered someone else's invite.
//
// FE-25: the server shows a shared list's household invite only to a signed-in
// viewer, so a visitor who taps Join while signed out leaves the link's own code
// behind, and the invite is asked for again once there is a session.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import {
  JOIN_CODE_KEY, REFERRAL_CODE_KEY, SHARE_CODE_KEY, SHARE_INVITE_KEY, SHARE_NAME_KEY, REDIRECT_KEY,
  claimPendingReferral, clearPendingInvites, consumeLanding, pendingPromptSource, resolveShareInvite,
  stashInviteLink, stashShareCode, stashShareInvite, takeShareCode,
} from './pendingLinks'
import { useAuthState } from '../hooks/useAuthState'
import {
  _resetClerkTokenRegistry, clerkResolving, notifyClerkExchanged, setClerkResolving, setClerkSignOut,
} from './clerkToken'

type Screen = 'login' | 'home' | 'profile' | 'settings-share'
const PATHS: Record<string, Screen> = {
  '/login': 'login',
  '/': 'home',
  '/profile': 'profile',
  '/share': 'settings-share',
}
const SIGNED_OUT: Screen[] = ['login']
const land = (path: string) => consumeLanding<Screen>(path, PATHS, SIGNED_OUT, 'home')

function reply(status: number): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => ({}) } as Response
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('a /join link becomes a prompt on landing (FE-4)', () => {
  it('turns a stored join code into the join prompt and removes the key', () => {
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'ABC', name: '' } })
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
  })

  it('offers it once: a second landing has no prompt', () => {
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    land('/')
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it('survives the round trip through Rally sign-in and is offered on return', () => {
    stashInviteLink('/join/ABC123')
    expect(land('/login')).toEqual({ screen: 'home', joinPrompt: { code: 'ABC123', name: '' } })
  })

  it('a shared-list invite wins; the join code waits for the next landing', () => {
    localStorage.setItem(JOIN_CODE_KEY, 'JOIN1')
    stashShareInvite('INV42', 'Tamika')
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'INV42', name: 'Tamika' } })
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('JOIN1')
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'JOIN1', name: '' } })
  })

  it('a join code outranks a remembered deep link', () => {
    sessionStorage.setItem(REDIRECT_KEY, '/profile')
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    expect(land('/login')).toEqual({ screen: 'home', joinPrompt: { code: 'ABC', name: '' } })
  })

  it('reports which kind of invite is waiting, without consuming it', () => {
    expect(pendingPromptSource()).toBeNull()
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    expect(pendingPromptSource()).toBe('join_link')
    stashShareInvite('INV42', 'Tamika')
    expect(pendingPromptSource()).toBe('share_link')
    // Peeking changed nothing.
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('ABC')
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBe('INV42')
  })
})

describe('clearPendingInvites', () => {
  it('removes the join code and the shared-list invite, and leaves the deep link alone', () => {
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    stashShareInvite('INV42', 'Tamika')
    sessionStorage.setItem(REDIRECT_KEY, '/profile')
    clearPendingInvites()
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBeNull()
    expect(localStorage.getItem(SHARE_NAME_KEY)).toBeNull()
    expect(sessionStorage.getItem(REDIRECT_KEY)).toBe('/profile')
  })
})

describe('claimPendingReferral: the Share & Earn code is kept until the server has answered', () => {
  const claimWith = (fetcher: (url: string, init: RequestInit) => Promise<Response>) => claimPendingReferral(fetcher)

  it('posts nothing when no code is waiting', async () => {
    const fetcher = vi.fn()
    await claimWith(fetcher)
    expect(fetcher).not.toHaveBeenCalled()
  })

  it('posts the code once, as JSON, to /api/referral/claim', async () => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    const fetcher = vi.fn(async () => reply(200))
    await claimWith(fetcher)
    expect(fetcher).toHaveBeenCalledTimes(1)
    const [url, init] = fetcher.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/referral/claim')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual({ code: 'XYZ' })
  })

  it.each([200, 400, 404])('removes the code after a %i: the server has answered', async (status) => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    await claimWith(async () => reply(status))
    expect(localStorage.getItem(REFERRAL_CODE_KEY)).toBeNull()
  })

  it.each([429, 500, 503])('keeps the code after a %i: it is worth another try', async (status) => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    await claimWith(async () => reply(status))
    expect(localStorage.getItem(REFERRAL_CODE_KEY)).toBe('XYZ')
  })

  it('keeps the code when the request never reaches the server', async () => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    await claimWith(async () => { throw new Error('offline') })
    expect(localStorage.getItem(REFERRAL_CODE_KEY)).toBe('XYZ')
  })

  it('a second call after a kept code posts again exactly once; after success it posts nothing', async () => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    const fetcher = vi.fn()
      .mockResolvedValueOnce(reply(503))
      .mockResolvedValueOnce(reply(200))
    await claimWith(fetcher)
    expect(fetcher).toHaveBeenCalledTimes(1)
    await claimWith(fetcher)
    expect(fetcher).toHaveBeenCalledTimes(2)
    await claimWith(fetcher)
    expect(fetcher).toHaveBeenCalledTimes(2)
  })

  it('two calls at once make one request', async () => {
    localStorage.setItem(REFERRAL_CODE_KEY, 'XYZ')
    let release: (r: Response) => void = () => {}
    const fetcher = vi.fn(() => new Promise<Response>(resolve => { release = resolve }))
    const first = claimWith(fetcher)
    const second = claimWith(fetcher)
    release(reply(200))
    await Promise.all([first, second])
    expect(fetcher).toHaveBeenCalledTimes(1)
  })
})

// Sign-out on a shared device. Rendering the real hook proves the wiring, not
// just the helper.
describe('sign-out clears what a visitor left waiting', () => {
  let logoutFails = false
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url === '/auth/logout') {
      if (logoutFails) throw new Error('offline')
      return { ok: true, status: 200, json: async () => ({ success: true }) } as Response
    }
    if (url === '/api/config') return { ok: true, status: 200, json: async () => ({ clerk_enabled: true }) } as Response
    return { ok: false, status: 404, json: async () => ({}) } as Response
  })

  beforeEach(() => {
    logoutFails = false
    _resetClerkTokenRegistry()
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    localStorage.setItem(JOIN_CODE_KEY, 'ABC')
    stashShareInvite('INV42', 'Tamika')
    sessionStorage.setItem(REDIRECT_KEY, '/profile')
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function setup() {
    const setScreen = vi.fn()
    const showToast = vi.fn()
    const hook = renderHook(() => useAuthState({ setScreen, showToast, onSignedIn: vi.fn() }))
    return { ...hook, setScreen, showToast }
  }

  it('after a successful sign-out the join code and shared-list invite are gone; the deep link is not touched', async () => {
    const { result, setScreen } = setup()
    setClerkSignOut(async () => {})
    await act(async () => { await result.current.handleLogout() })
    expect(setScreen).toHaveBeenCalledWith('login', true)
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBeNull()
    expect(localStorage.getItem(SHARE_NAME_KEY)).toBeNull()
    expect(sessionStorage.getItem(REDIRECT_KEY)).toBe('/profile')
  })

  it('a share code waiting for sign-in is forgotten too', async () => {
    stashShareCode('abc123')
    const { result } = setup()
    setClerkSignOut(async () => {})
    await act(async () => { await result.current.handleLogout() })
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBeNull()
  })

  it('and it stays when the sign-out did not happen', async () => {
    logoutFails = true
    stashShareCode('abc123')
    const { result } = setup()
    setClerkSignOut(async () => {})
    await act(async () => { await result.current.handleLogout() })
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBe('abc123')
  })

  it('they are gone before Rally sign-out starts, which may leave the page', async () => {
    const { result } = setup()
    let joinAtRallySignOut: string | null = 'unset'
    setClerkSignOut(async () => { joinAtRallySignOut = localStorage.getItem(JOIN_CODE_KEY) })
    await act(async () => { await result.current.handleLogout() })
    expect(joinAtRallySignOut).toBeNull()
  })

  it('after a failed sign-out (network) they remain: the person is still signed in', async () => {
    logoutFails = true
    const signOut = vi.fn(async () => {})
    const { result, setScreen } = setup()
    setClerkSignOut(signOut)
    await act(async () => { await result.current.handleLogout() })
    expect(setScreen).not.toHaveBeenCalled()
    expect(signOut).not.toHaveBeenCalled()
    expect(localStorage.getItem(JOIN_CODE_KEY)).toBe('ABC')
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBe('INV42')
    expect(sessionStorage.getItem(REDIRECT_KEY)).toBe('/profile')
  })
})


describe('clearPendingInvites also forgets a share code (FE-25)', () => {
  it('removes SHARE_CODE_KEY', () => {
    stashShareCode('abc123')
    clearPendingInvites()
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBeNull()
    expect(takeShareCode()).toBeNull()
  })
})

describe('a share code waits for the session (FE-25)', () => {
  it('takeShareCode returns the stashed code once, then null', () => {
    stashShareCode('abc123')
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBe('abc123')
    expect(takeShareCode()).toBe('abc123')
    expect(takeShareCode()).toBeNull()
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBeNull()
  })

  it.each(['../auth/me', 'abc/def', 'a b', 'a?b=1', '<script>', '', '%2e%2e'])(
    'stores nothing for the code %j, and never fetches for it', async (bad) => {
      stashShareCode(bad)
      expect(localStorage.length).toBe(0)
      const fetcher = vi.fn()
      await resolveShareInvite(fetcher)
      expect(fetcher).not.toHaveBeenCalled()
    },
  )

  it('a bad value planted in storage is dropped, not fetched', async () => {
    localStorage.setItem(SHARE_CODE_KEY, '../auth/me')
    const fetcher = vi.fn()
    await resolveShareInvite(fetcher)
    expect(fetcher).not.toHaveBeenCalled()
    expect(localStorage.getItem(SHARE_CODE_KEY)).toBeNull()
  })
})

describe('resolveShareInvite asks the server again, with a session (FE-25)', () => {
  const ok = (body: unknown) => async () => ({ ok: true, status: 200, json: async () => body }) as Response
  const status = (code: number) => async () => ({ ok: code >= 200 && code < 300, status: code, json: async () => ({}) }) as Response

  afterEach(() => {
    vi.useRealTimers()
  })

  it('turns the answer into the join prompt, naming the sharer, and asks exactly once', async () => {
    stashShareCode('abc123')
    const fetcher = vi.fn(ok({ invite_code: 'INV9', sharer_name: 'Sam', can_join: true }))
    await expect(resolveShareInvite(fetcher)).resolves.toBe('invite')
    expect(fetcher).toHaveBeenCalledTimes(1)
    expect(fetcher).toHaveBeenCalledWith('/api/shared/abc123')
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'INV9', name: 'Sam' } })

    // Nothing is left to ask: a second call makes no request and offers no second prompt.
    await expect(resolveShareInvite(fetcher)).resolves.toBe('none')
    expect(fetcher).toHaveBeenCalledTimes(1)
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it('the invite it keeps is reported as a share-link prompt, for measurement', async () => {
    stashShareCode('abc123')
    await resolveShareInvite(ok({ invite_code: 'INV9', sharer_name: 'Sam' }))
    expect(pendingPromptSource()).toBe('share_link')
  })

  it('uses an empty name when the server sends none', async () => {
    stashShareCode('abc123')
    await resolveShareInvite(ok({ invite_code: 'INV9' }))
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'INV9', name: '' } })
  })

  it.each([
    ['no invite_code', ok({ sharer_name: 'Sam', can_join: true })],
    ['an empty invite_code', ok({ invite_code: '', sharer_name: 'Sam' })],
    ['an invite_code that is not text', ok({ invite_code: 42 })],
    ['invalid JSON', async () => ({ ok: true, status: 200, json: async () => { throw new SyntaxError('Unexpected token <') } }) as Response],
  ])('offers nothing for a 200 with %s, and spends the code', async (_label, fetcher) => {
    stashShareCode('abc123')
    await expect(resolveShareInvite(fetcher)).resolves.toBe('none')
    expect(land('/')).toEqual({ screen: 'home' })
    expect(takeShareCode()).toBeNull()
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBeNull()
  })

  it('a 404 offers nothing and spends the code; the page is simply home', async () => {
    stashShareCode('abc123')
    await expect(resolveShareInvite(status(404))).resolves.toBe('none')
    expect(takeShareCode()).toBeNull()
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it('a 410 reports an expired link and spends the code', async () => {
    stashShareCode('abc123')
    await expect(resolveShareInvite(status(410))).resolves.toBe('expired')
    expect(takeShareCode()).toBeNull()
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it.each([
    ['a 503', status(503)],
    ['a 500', status(500)],
    ['a 429', status(429)],
    ['a network error', async () => { throw new TypeError('Failed to fetch') }],
    ['a reply cut off while it was being read', async () => ({ ok: true, status: 200, json: async () => { throw new TypeError('network error') } }) as Response],
  ])('%s keeps the code for the next sign-in', async (_label, fetcher) => {
    stashShareCode('abc123')
    await expect(resolveShareInvite(fetcher)).resolves.toBe('retry')
    expect(land('/')).toEqual({ screen: 'home' })
    expect(takeShareCode()).toBe('abc123')
  })

  it('gives up after four seconds when the server never answers, and keeps the code', async () => {
    vi.useFakeTimers()
    stashShareCode('abc123')
    const fetcher = vi.fn(() => new Promise<Response>(() => {}))
    let outcome: string | undefined
    void resolveShareInvite(fetcher).then(o => { outcome = o })

    await vi.advanceTimersByTimeAsync(3_999)
    expect(outcome).toBeUndefined()
    await vi.advanceTimersByTimeAsync(1)
    expect(outcome).toBe('retry')
    expect(takeShareCode()).toBe('abc123')
  })

  it('a reply that arrives after the wait is over offers nothing later', async () => {
    vi.useFakeTimers()
    stashShareCode('abc123')
    let answer: (r: Response) => void = () => {}
    const fetcher = vi.fn(() => new Promise<Response>(resolve => { answer = resolve }))
    const done = resolveShareInvite(fetcher)
    await vi.advanceTimersByTimeAsync(4_000)
    await done

    answer({ ok: true, status: 200, json: async () => ({ invite_code: 'LATE', sharer_name: 'Sam' }) } as Response)
    await vi.advanceTimersByTimeAsync(10)
    expect(localStorage.getItem(SHARE_INVITE_KEY)).toBeNull()
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it('two calls at once make one request and one prompt', async () => {
    stashShareCode('abc123')
    let answer: (r: Response) => void = () => {}
    const fetcher = vi.fn(() => new Promise<Response>(resolve => { answer = resolve }))
    const first = resolveShareInvite(fetcher)
    const second = resolveShareInvite(fetcher)
    answer({ ok: true, status: 200, json: async () => ({ invite_code: 'INV9', sharer_name: 'Sam' }) } as Response)
    await expect(first).resolves.toBe('invite')
    // The second waited for the same answer; only the first reports it.
    await expect(second).resolves.toBe('none')
    expect(fetcher).toHaveBeenCalledTimes(1)
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'INV9', name: 'Sam' } })
    expect(land('/')).toEqual({ screen: 'home' })
  })

  it('works with a server that already showed the invite on the first visit: one prompt, not two', async () => {
    stashShareInvite('INV9', 'Sam') // the page-load stash of an older server
    stashShareCode('abc123')
    await resolveShareInvite(ok({ invite_code: 'INV9', sharer_name: 'Sam' }))
    expect(land('/')).toEqual({ screen: 'home', joinPrompt: { code: 'INV9', name: 'Sam' } })
    expect(land('/')).toEqual({ screen: 'home' })
  })
})

describe('sign-in waits for the app before it stops showing the loading screen (FE-25)', () => {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url === '/auth/me') return { ok: true, status: 200, json: async () => ({ logged_in: true, user_id: 'u7' }) } as Response
    if (url === '/api/config') return { ok: true, status: 200, json: async () => ({ clerk_enabled: true }) } as Response
    return { ok: false, status: 404, json: async () => ({}) } as Response
  })

  beforeEach(() => {
    _resetClerkTokenRegistry()
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('holds "resolving" until onSignedIn has settled, so the login screen never flashes', async () => {
    setClerkResolving(true)
    let finish: () => void = () => {}
    const onSignedIn = vi.fn(() => new Promise<void>(resolve => { finish = resolve }))
    renderHook(() => useAuthState({ setScreen: vi.fn(), showToast: vi.fn(), onSignedIn }))

    act(() => notifyClerkExchanged())
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledTimes(1))
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 25)) })
    expect(clerkResolving()).toBe(true)

    await act(async () => { finish() })
    await waitFor(() => expect(clerkResolving()).toBe(false))
  })

  it('still stops waiting when onSignedIn fails, and says the sign-in did not complete', async () => {
    setClerkResolving(true)
    const onSignedIn = vi.fn(async () => { throw new Error('boom') })
    const { result } = renderHook(() => useAuthState({ setScreen: vi.fn(), showToast: vi.fn(), onSignedIn }))

    act(() => notifyClerkExchanged())
    await waitFor(() => expect(clerkResolving()).toBe(false))
    expect(result.current.error).toMatch(/could not be completed/i)
  })
})
