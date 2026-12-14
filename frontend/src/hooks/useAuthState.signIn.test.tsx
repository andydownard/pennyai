// Rally sign-in, as the app sees it: the edges useAuthState.test.tsx and
// pendingLinks.join.test.ts leave open.
//
//   - A failed hand-off takes the loading screen down, so its message shows.
//   - A 200 from /auth/me that says "not logged in" never enters the app.
//   - A server that cannot be reached turns Rally off, so the login screen
//     stops waiting and says sign-in is unavailable.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { useAuthState } from './useAuthState'
import { _resetClerkTokenRegistry, clerkResolving, notifyClerkExchanged, setClerkResolving } from '../auth/clerkToken'

function json(status: number, body: unknown) {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

let me: () => Promise<Response>
let config: () => Promise<Response>
const settle = () => new Promise(r => setTimeout(r, 10))

function setup() {
  const onSignedIn = vi.fn()
  const hook = renderHook(() => useAuthState({ setScreen: vi.fn(), showToast: vi.fn(), onSignedIn }))
  return { ...hook, onSignedIn }
}

describe('Rally sign-in', () => {
  beforeEach(() => {
    _resetClerkTokenRegistry()
    me = async () => json(401, { error: 'Not logged in' })
    config = async () => json(200, { clerk_enabled: true })
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === '/auth/me') return me()
      if (url === '/api/config') return config()
      return json(404, {})
    }))
  })
  afterEach(async () => {
    await settle()
    vi.unstubAllGlobals()
  })

  it('a failed hand-off takes the loading screen down, so its message can be read', async () => {
    setClerkResolving(true)
    const { result } = setup()
    await waitFor(() => expect(result.current.clerkEnabled).toBe(true))

    act(() => notifyClerkExchanged('This account is already connected to a different Rally sign-in.'))

    expect(clerkResolving()).toBe(false)
    expect(result.current.error).toMatch(/already connected/)
  })

  it('does not enter the app when /auth/me answers 200 but says nobody is logged in', async () => {
    me = async () => json(200, { logged_in: false })
    const { result, onSignedIn } = setup()

    act(() => notifyClerkExchanged())

    await waitFor(() => expect(result.current.error).toMatch(/could not be completed/i))
    expect(onSignedIn).not.toHaveBeenCalled()
  })

  it('turns Rally off, not unknown, when the server cannot be reached', async () => {
    config = async () => { throw new TypeError('offline') }
    const { result } = setup()
    await waitFor(() => expect(result.current.clerkEnabled).toBe(false))
  })
})
