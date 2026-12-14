// ClerkTokenBridge is the only link between Clerk's React hooks and the plain
// modules that need them. Without it requests carry no Rally token (the
// exchange answers 401), and sign-out leaves the Rally session alive for the
// next person on a shared phone.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render } from '@testing-library/react'

let getToken: () => Promise<string | null> = async () => 'tok_1'
const signOut = vi.fn(async (_options?: unknown) => {})
const clerk = { signOut }

vi.mock('@clerk/clerk-react', () => ({
  useAuth: () => ({ getToken }),
  useClerk: () => clerk,
}))

import { ClerkTokenBridge } from './ClerkTokenBridge'
import { _resetClerkTokenRegistry, clerkSignOut } from './clerkToken'
import { fetchAPI, fetchAction } from '../api'

const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => ({ ok: true, status: 200, json: async () => ({}) }) as Response)

/** The Authorization header of the nth request that reached the server. */
const bearerOf = (n: number) => new Headers(fetchMock.mock.calls[n][1]?.headers).get('Authorization')

describe('ClerkTokenBridge', () => {
  beforeEach(() => {
    _resetClerkTokenRegistry()
    getToken = async () => 'tok_1'
    signOut.mockClear()
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    vi.stubEnv('VITE_CLERK_PUBLISHABLE_KEY', 'pk_test_abc')
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  it('while mounted, requests carry the Rally session token', async () => {
    render(<ClerkTokenBridge />)
    await fetchAction('/auth/clerk/exchange', { method: 'POST' })
    expect(bearerOf(0)).toBe('Bearer tok_1')
  })

  // Rally's tokens live about a minute: one read at mount would soon be refused.
  it('asks Rally for a fresh token on every request', async () => {
    const tokens = ['tok_1', 'tok_2']
    getToken = async () => tokens.shift() ?? null
    render(<ClerkTokenBridge />)

    await fetchAPI('/api/list')
    await fetchAPI('/api/list')

    expect([bearerOf(0), bearerOf(1)]).toEqual(['Bearer tok_1', 'Bearer tok_2'])
  })

  it('follows Rally to a new session: the next request carries its token', async () => {
    const view = render(<ClerkTokenBridge />)
    getToken = async () => 'tok_new_session'
    view.rerender(<ClerkTokenBridge />)

    await fetchAPI('/api/list')

    expect(bearerOf(0)).toBe('Bearer tok_new_session')
  })

  // RootProviders falls back to the bare app if the Rally provider fails.
  it('once unmounted, no token is attached', async () => {
    render(<ClerkTokenBridge />).unmount()
    await fetchAPI('/api/list')
    expect(bearerOf(0)).toBeNull()
  })

  it("Rally sign-out lands on Groflo's own login screen, never a page on the Rally primary", async () => {
    render(<ClerkTokenBridge />)
    await clerkSignOut()
    expect(signOut).toHaveBeenCalledTimes(1)
    expect(signOut).toHaveBeenCalledWith({ redirectUrl: `${window.location.origin}/login` })
  })

  it('once unmounted, signing out no longer reaches Rally', async () => {
    render(<ClerkTokenBridge />).unmount()
    await clerkSignOut()
    expect(signOut).not.toHaveBeenCalled()
  })
})
