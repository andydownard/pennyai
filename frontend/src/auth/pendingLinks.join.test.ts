// A household invite is offered, never redeemed behind the person's back.
//
// FE-4: a /join/<code> link becomes the join prompt on landing; the referral
// claim is a pure function that keeps its code on a retryable failure; sign-out
// clears what a signed-out visitor left waiting, so the next person to sign in
// on a shared device is not offered someone else's invite.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import {
  JOIN_CODE_KEY, REFERRAL_CODE_KEY, SHARE_INVITE_KEY, SHARE_NAME_KEY, REDIRECT_KEY,
  claimPendingReferral, clearPendingInvites, consumeLanding, pendingPromptSource,
  stashInviteLink, stashShareInvite,
} from './pendingLinks'
import { useAuthState } from '../hooks/useAuthState'
import { _resetClerkTokenRegistry, setClerkSignOut } from './clerkToken'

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
