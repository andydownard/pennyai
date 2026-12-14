// Sign-in and sign-out, as the app sees them.
//
// Sign-out must end BOTH sessions — Groflo's and Rally's — and leave the user
// on the login screen for good: no automatic exchange afterwards, no loop.
// Sign-in must hand /auth/me to the app so a pending invite is honoured.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, renderHook, waitFor } from '@testing-library/react'

let clerkAuth = { isLoaded: true, isSignedIn: true, sessionId: 'sess_1' }
vi.mock('@clerk/clerk-react', () => ({
  useAuth: () => clerkAuth,
}))

vi.mock('../analytics', async (original) => ({ ...(await original<typeof import('../analytics')>()), resetAnalytics: vi.fn() }))
import { resetAnalytics } from '../analytics'
import { useAuthState, type MeResponse } from './useAuthState'
import { ClerkSessionExchange } from '../auth/ClerkSessionExchange'
import { memoryOpStore, setOpStore } from '../offlineQueue'
import {
  _resetClerkTokenRegistry,
  notifyClerkExchanged,
  setClerkSignOut,
} from '../auth/clerkToken'

interface Call { url: string; method: string }
let calls: Call[] = []
let failLogout = false
let failLogoutStatus = 0
let me: { status: number; body: unknown } = { status: 401, body: { error: 'Not logged in' } }
let config: unknown = { clerk_enabled: true }

function json(status: number, body: unknown) {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
  const url = String(input)
  calls.push({ url, method: init?.method || 'GET' })
  if (url === '/api/config') return json(200, config)
  if (url === '/auth/logout') {
    if (failLogout) throw new Error('offline')
    if (failLogoutStatus) return json(failLogoutStatus, { error: "Couldn't sign out. Try again." })
    return json(200, { success: true })
  }
  if (url === '/auth/me') return json(me.status, me.body)
  if (url === '/auth/clerk/exchange') return json(200, { success: true, user_id: 'u1' })
  return json(404, {})
})

const posts = (url: string) => calls.filter(c => c.url === url && c.method === 'POST').length
const settle = () => new Promise(r => setTimeout(r, 10))

function setup(beforeSignOut?: () => Promise<boolean>) {
  const setScreen = vi.fn()
  const showToast = vi.fn()
  const onSignedIn = vi.fn()
  const hook = renderHook(() => useAuthState({ setScreen, showToast, onSignedIn, beforeSignOut }))
  return { ...hook, setScreen, showToast, onSignedIn }
}

describe('useAuthState', () => {
  beforeEach(() => {
    calls = []
    failLogout = false
    failLogoutStatus = 0
    me = { status: 401, body: { error: 'Not logged in' } }
    config = { clerk_enabled: true }
    clerkAuth = { isLoaded: true, isSignedIn: true, sessionId: 'sess_1' }
    sessionStorage.clear()
    _resetClerkTokenRegistry()
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    vi.stubEnv('VITE_CLERK_PUBLISHABLE_KEY', '')
  })
  afterEach(async () => {
    await settle()
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  describe('sign-out', () => {
    // Sign-out ends with a fresh load of /login; jsdom cannot navigate, so the
    // load is recorded instead.
    const realLocation = window.location
    let replace = vi.fn()
    beforeEach(() => {
      replace = vi.fn()
      Object.defineProperty(window, 'location', {
        value: { href: 'http://localhost/list', origin: 'http://localhost', pathname: '/list', replace },
        writable: true,
        configurable: true,
      })
      localStorage.clear()
    })
    afterEach(() => {
      Object.defineProperty(window, 'location', { value: realLocation, writable: true, configurable: true })
    })

    it('ends the Groflo session, then the Rally session, then shows login', async () => {
      const order: string[] = []
      const { result, setScreen } = setup()
      setClerkSignOut(async () => { order.push(posts('/auth/logout') === 1 ? 'rally-after-logout' : 'rally-too-early') })
      setScreen.mockImplementation((s: string) => { order.push(`screen:${s}`) })

      await act(async () => { await result.current.handleLogout() })

      expect(posts('/auth/logout')).toBe(1)
      expect(order).toEqual(['rally-after-logout', 'screen:login'])
      expect(setScreen).toHaveBeenCalledWith('login', true)
    })

    it('calls none of the retired sign-in endpoints', async () => {
      const { result } = setup()
      await act(async () => { await result.current.handleLogout() })
      await settle()
      for (const { url } of calls) {
        expect(url).not.toMatch(/send-code|verify-code|\/auth\/google|\/auth\/email|auth\/link/)
      }
    })

    it('still reaches the login screen when Rally sign-out fails', async () => {
      const { result, setScreen } = setup()
      setClerkSignOut(async () => { throw new Error('network') })
      await act(async () => { await result.current.handleLogout() })
      expect(setScreen).toHaveBeenCalledWith('login', true)
    })

    it('stays put and says so when the Groflo session could not be ended', async () => {
      failLogout = true
      const signOut = vi.fn(async () => {})
      const { result, setScreen, showToast } = setup()
      setClerkSignOut(signOut)

      await act(async () => { await result.current.handleLogout() })

      expect(signOut).not.toHaveBeenCalled()
      expect(setScreen).not.toHaveBeenCalled()
      expect(showToast).toHaveBeenCalledWith(expect.stringMatching(/sign out/i), 'error')
    })

    it('drops the offline check-off queue once the Groflo session has ended (Build requirement 7)', async () => {
      const store = memoryOpStore()
      setOpStore(store)
      await store.put({ opId: 'a', scope: 'u1:7', userId: 'u1', householdId: 7, itemId: 1, checked: true, queuedAt: 1 })
      const { result } = setup()
      await act(async () => { await result.current.handleLogout() })
      expect(await store.all()).toEqual([])
      setOpStore(null)
    })

    it('keeps the queue when the Groflo session could not be ended', async () => {
      failLogout = true
      const store = memoryOpStore()
      setOpStore(store)
      await store.put({ opId: 'a', scope: 'u1:7', userId: 'u1', householdId: 7, itemId: 1, checked: true, queuedAt: 1 })
      const { result } = setup()
      await act(async () => { await result.current.handleLogout() })
      expect(await store.all()).toHaveLength(1)
      setOpStore(null)
    })

    it('after the account is deleted, signs out of Rally and shows login without /auth/logout, even offline', async () => {
      // The delete already ended the Groflo session and cleared its cookie.
      failLogout = true
      const signOut = vi.fn(async () => {})
      const { result, setScreen, showToast } = setup()
      setClerkSignOut(signOut)

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(posts('/auth/logout')).toBe(0)
      expect(signOut).toHaveBeenCalledTimes(1)
      expect(setScreen).toHaveBeenCalledWith('login', true)
      expect(showToast).not.toHaveBeenCalled()
      // The next person on this device is not counted as the deleted account.
      expect(resetAnalytics).toHaveBeenCalled()
    })

    it('stays put and says so when the server could not end the session', async () => {
      failLogoutStatus = 500
      const signOut = vi.fn(async () => {})
      const { result, setScreen, showToast } = setup()
      setClerkSignOut(signOut)

      await act(async () => { await result.current.handleLogout() })

      expect(signOut).not.toHaveBeenCalled()
      expect(setScreen).not.toHaveBeenCalled()
      expect(showToast).toHaveBeenCalledWith(expect.stringMatching(/sign out/i), 'error')
    })

    it('signing out removes only this browser from household nudges', async () => {
      const order: string[] = []
      const endpoint = 'https://fcm.googleapis.com/fcm/send/this-phone'
      const unsubscribe = vi.fn(async () => { order.push(posts('/auth/logout') === 1 ? 'unsubscribe-after-logout' : 'unsubscribe-too-early'); return true })
      Object.defineProperty(navigator, 'serviceWorker', {
        configurable: true,
        value: { getRegistration: async () => ({ pushManager: { getSubscription: async () => ({ endpoint, unsubscribe }) } }) },
      })
      Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'granted' } })
      try {
        const { result } = setup()
        await act(async () => { await result.current.handleLogout() })
        // The server is told which device signed out, and the browser drops it.
        const logout = fetchMock.mock.calls.find(([url]) => String(url) === '/auth/logout')
        expect(JSON.parse(String(logout?.[1]?.body))).toEqual({ endpoint })
        expect(order).toEqual(['unsubscribe-after-logout'])
      } finally {
        Reflect.deleteProperty(navigator, 'serviceWorker')
        Reflect.deleteProperty(window, 'PushManager')
        Reflect.deleteProperty(window, 'Notification')
      }
    })

    it('a double tap signs out once', async () => {
      const signOut = vi.fn(async () => {})
      const { result } = setup()
      setClerkSignOut(signOut)
      await act(async () => {
        await Promise.all([result.current.handleLogout(), result.current.handleLogout()])
      })
      expect(posts('/auth/logout')).toBe(1)
      expect(signOut).toHaveBeenCalledTimes(1)
    })

    it('logout → login is stable: nothing exchanges again and the screen stays on login', async () => {
      // A signed-in Rally session is exchanged once on arrival.
      me = { status: 200, body: { logged_in: true, user_id: 'u7' } }
      const { result, setScreen, onSignedIn } = setup()
      const exchange = render(<ClerkSessionExchange />)
      await waitFor(() => expect(onSignedIn).toHaveBeenCalledTimes(1))
      expect(posts('/auth/clerk/exchange')).toBe(1)

      // Sign out. Rally reports the session ended.
      setClerkSignOut(async () => {
        clerkAuth = { isLoaded: true, isSignedIn: false, sessionId: '' }
        exchange.rerender(<ClerkSessionExchange />)
      })
      me = { status: 401, body: { error: 'Not logged in' } }
      await act(async () => { await result.current.handleLogout() })
      await settle()

      expect(setScreen).toHaveBeenLastCalledWith('login', true)
      expect(setScreen.mock.calls.filter(c => c[0] === 'login')).toHaveLength(1)
      expect(posts('/auth/clerk/exchange')).toBe(1)
      expect(onSignedIn).toHaveBeenCalledTimes(1)
    })

    it('logout → login is stable even if the Rally session survives a reload', async () => {
      me = { status: 200, body: { logged_in: true, user_id: 'u7' } }
      const { result, setScreen, onSignedIn } = setup()
      const first = render(<ClerkSessionExchange />)
      await waitFor(() => expect(onSignedIn).toHaveBeenCalledTimes(1))

      // Rally sign-out fails; the same Clerk session is still alive.
      setClerkSignOut(async () => { throw new Error('network') })
      await act(async () => { await result.current.handleLogout() })

      // Reload: the exchange component mounts again with the same session.
      first.unmount()
      render(<ClerkSessionExchange />)
      await settle()

      expect(posts('/auth/clerk/exchange')).toBe(1)
      expect(onSignedIn).toHaveBeenCalledTimes(1)
      expect(setScreen).toHaveBeenLastCalledWith('login', true)
    })

    // FIX_LIST row 25: the next person on a shared phone starts clean.
    it('forgets the last person\'s local state before Rally sign-out, then loads /login afresh', async () => {
      const order: string[] = []
      localStorage.setItem('ob_name', '1')
      localStorage.setItem('nps_dismissed_at', '1700000000000')
      localStorage.setItem('groflo_install_dismissed', '1')
      setClerkSignOut(async () => { order.push(localStorage.getItem('ob_name') === null ? 'rally-after-forget' : 'rally-before-forget') })
      replace.mockImplementation((url: string) => { order.push(`load:${url}`) })
      const { result } = setup()

      await act(async () => { await result.current.handleLogout() })

      // The fresh load drops what the last person left in memory: the admin
      // menu and their list.
      expect(order).toEqual(['rally-after-forget', 'load:/login'])
      expect(localStorage.getItem('nps_dismissed_at')).toBeNull()
      expect(localStorage.getItem('groflo_install_dismissed')).toBe('1')
    })

    it('still loads /login afresh when Rally sign-out fails', async () => {
      setClerkSignOut(async () => { throw new Error('network') })
      const { result } = setup()
      await act(async () => { await result.current.handleLogout() })
      expect(replace).toHaveBeenCalledWith('/login')
    })

    it('keeps the local state and the page when the Groflo session could not be ended', async () => {
      failLogout = true
      localStorage.setItem('ob_name', '1')
      const { result } = setup()

      await act(async () => { await result.current.handleLogout() })

      expect(localStorage.getItem('ob_name')).toBe('1')
      expect(replace).not.toHaveBeenCalled()
    })

    // Review of PR 169: a 502 is not a sign-out. The session cookie is still good,
    // so clearing and reloading would only reopen the account with its state gone.
    it('keeps the session, the local state and the page when the logout request is refused', async () => {
      failLogoutStatus = 502
      localStorage.setItem('ob_name', '1')
      const signOut = vi.fn(async () => {})
      setClerkSignOut(signOut)
      const { result, setScreen, showToast } = setup()

      await act(async () => { await result.current.handleLogout() })

      expect(showToast).toHaveBeenCalledWith("Couldn't sign out. Try again.", 'error')
      expect(signOut).not.toHaveBeenCalled()
      expect(setScreen).not.toHaveBeenCalled()
      expect(replace).not.toHaveBeenCalled()
      expect(localStorage.getItem('ob_name')).toBe('1')
      expect(localStorage.getItem('groflo_signed_out')).toBeNull()
    })

    // A reload must never sign the person back in through a Rally session that
    // outlived sign-out (ClerkSessionExchange waits while this mark is set).
    it('marks the device signed out before it reloads', async () => {
      const { result } = setup()
      await act(async () => { await result.current.handleLogout() })
      expect(localStorage.getItem('groflo_signed_out')).toBe('1')
      expect(replace).toHaveBeenCalledWith('/login')
    })

    // Changes not yet synced would be lost with the reload: the app sends them
    // first and asks before dropping any. "Stay signed in" keeps everything.
    it('asks first, and a shopper who stays keeps the session and the page', async () => {
      localStorage.setItem('ob_name', '1')
      const beforeSignOut = vi.fn(async () => false)
      const { result } = setup(beforeSignOut)

      await act(async () => { await result.current.handleLogout() })

      expect(beforeSignOut).toHaveBeenCalledTimes(1)
      expect(posts('/auth/logout')).toBe(0)
      expect(replace).not.toHaveBeenCalled()
      expect(localStorage.getItem('ob_name')).toBe('1')
    })

    it('signs out once the pending changes are sent, or the shopper lets them go', async () => {
      const order: string[] = []
      const beforeSignOut = vi.fn(async () => { order.push(posts('/auth/logout') === 0 ? 'before-logout' : 'too-late'); return true })
      const { result } = setup(beforeSignOut)

      await act(async () => { await result.current.handleLogout() })

      expect(order).toEqual(['before-logout'])
      expect(posts('/auth/logout')).toBe(1)
      expect(replace).toHaveBeenCalledWith('/login')
    })
  })

  describe('sign-in', () => {
    it('hands /auth/me to the app once the exchange succeeds', async () => {
      const body: MeResponse = { logged_in: true, user_id: 'u7', name: 'Tamika Jones' }
      me = { status: 200, body }
      const { onSignedIn } = setup()

      act(() => notifyClerkExchanged())

      await waitFor(() => expect(onSignedIn).toHaveBeenCalledWith(body))
    })

    it('shows the server\'s message when the exchange fails, and does not enter the app', async () => {
      const { result, onSignedIn } = setup()
      act(() => notifyClerkExchanged('This account is already connected to a different Rally sign-in.'))
      await waitFor(() => expect(result.current.error).toMatch(/already connected/))
      expect(onSignedIn).not.toHaveBeenCalled()
    })

    it('does not enter the app if the session did not take', async () => {
      const { result, onSignedIn } = setup()
      act(() => notifyClerkExchanged())
      await waitFor(() => expect(result.current.error).toMatch(/could not be completed/i))
      expect(onSignedIn).not.toHaveBeenCalled()
    })
  })

  describe('/api/config', () => {
    it('is unknown (null) until the server answers, then true', async () => {
      const { result } = setup()
      expect(result.current.clerkEnabled).toBeNull()
      await waitFor(() => expect(result.current.clerkEnabled).toBe(true))
    })

    it('is false when the server says clerk_enabled: false', async () => {
      config = { clerk_enabled: false }
      const { result } = setup()
      await waitFor(() => expect(result.current.clerkEnabled).toBe(false))
    })

    it('is false when the field is absent', async () => {
      config = {}
      const { result } = setup()
      await waitFor(() => expect(result.current.clerkEnabled).toBe(false))
    })
  })
})
