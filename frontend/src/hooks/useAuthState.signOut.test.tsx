// Sign-out on a shared phone: the paths useAuthState.test.tsx and
// pendingLinks.join.test.ts leave open. Nothing of one account may reach the
// next person.
//
//   - A deleted account (the server has already ended its session) still
//     leaves nothing on the phone, and is never asked to stay.
//   - A sign-out the server refused changes nothing: the phone keeps taking
//     household nudges for the person who is still signed in.
//   - The queue and the push subscription are let go before the Rally
//     sign-out, which may leave the page.
//   - Check-offs made offline go to the server while the session is still
//     good; ones the shopper lets go are never sent later.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, renderHook } from '@testing-library/react'

vi.mock('../analytics', async (original) => ({ ...(await original<typeof import('../analytics')>()), resetAnalytics: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { tap: vi.fn(), double: vi.fn(), heavy: vi.fn() } }))

import { resetAnalytics } from '../analytics'
import { useAuthState } from './useAuthState'
import { useListState } from './useListState'
import { memoryOpStore, setOpStore, clearOfflineQueue, type CheckOp, type OpStore } from '../offlineQueue'
import { _resetClerkTokenRegistry, setClerkSignOut } from '../auth/clerkToken'
import { JOIN_CODE_KEY, SHARE_INVITE_KEY, stashShareInvite } from '../auth/pendingLinks'

interface Call { url: string; method: string }
let calls: Call[] = []
let logoutStatus = 200
let store: OpStore

const milk = (checked: boolean) => ({ id: 1, name: 'Milk', brand: '', department: 'Dairy', quantity: 1, size: '', notes: '', checked, urgent: false, claimed_by_id: null, claimed_by_name: '', check_version: checked ? 1 : 0 })

function json(status: number, body: unknown) {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
  const url = String(input)
  calls.push({ url, method: init?.method || 'GET' })
  if (url === '/api/config') return json(200, { clerk_enabled: true })
  if (url === '/auth/logout') return json(logoutStatus, {})
  if (url === '/api/list') return json(200, [milk(false)])
  if (url === '/api/list/swaps') return json(200, [])
  if (url === '/api/list/1/toggle') return json(200, milk(true))
  return json(404, {})
})

const sentTo = (url: string, method: string) => calls.filter(c => c.url === url && c.method === method).length
const settle = () => new Promise(r => setTimeout(r, 10))

/** A check-off the last person made offline, still waiting in the phone's queue. */
const waiting: CheckOp = { opId: 'a', scope: 'u1:7', userId: 'u1', householdId: 7, itemId: 1, checked: true, queuedAt: 1 }

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { value: v, configurable: true })
}

/** This browser has a push subscription for household nudges. */
function subscribeThisPhone(unsubscribe: () => Promise<boolean>) {
  Object.defineProperty(navigator, 'serviceWorker', {
    configurable: true,
    value: { getRegistration: async () => ({ pushManager: { getSubscription: async () => ({ endpoint: 'https://push.example/this-phone', unsubscribe }) } }) },
  })
  Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'granted' } })
}

function setup(beforeSignOut?: () => Promise<boolean>) {
  const setScreen = vi.fn()
  const showToast = vi.fn()
  const hook = renderHook(() => useAuthState({ setScreen, showToast, onSignedIn: vi.fn(), beforeSignOut }))
  return { ...hook, setScreen, showToast }
}

describe('sign-out on a shared phone', () => {
  // Sign-out ends with a fresh load of /login; jsdom cannot navigate, so the
  // load is recorded instead.
  const realLocation = window.location
  let replace = vi.fn()

  beforeEach(() => {
    calls = []
    logoutStatus = 200
    store = memoryOpStore()
    setOpStore(store)
    localStorage.clear()
    sessionStorage.clear()
    _resetClerkTokenRegistry()
    vi.mocked(resetAnalytics).mockClear()
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    vi.stubEnv('VITE_CLERK_PUBLISHABLE_KEY', '')
    replace = vi.fn()
    Object.defineProperty(window, 'location', {
      value: { href: 'http://localhost/list', origin: 'http://localhost', pathname: '/list', replace },
      writable: true,
      configurable: true,
    })
  })
  afterEach(async () => {
    await settle()
    setOnline(true)
    await clearOfflineQueue()
    setOpStore(null)
    Reflect.deleteProperty(navigator, 'serviceWorker')
    Reflect.deleteProperty(window, 'PushManager')
    Reflect.deleteProperty(window, 'Notification')
    Object.defineProperty(window, 'location', { value: realLocation, writable: true, configurable: true })
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  // The delete already ended the Groflo session, so /auth/logout is skipped
  // (PR 170). Everything else sign-out does for the next person still happens.
  describe('after the account is deleted', () => {
    it('is never asked about unsynced changes: it always ends on a fresh /login', async () => {
      const beforeSignOut = vi.fn(async () => false)
      const { result } = setup(beforeSignOut)

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(beforeSignOut).not.toHaveBeenCalled()
      expect(replace).toHaveBeenCalledWith('/login')
    })

    it("forgets the account's keys and marks the phone signed out", async () => {
      localStorage.setItem('ob_name', '1')
      localStorage.setItem('storeOrderNotified_Kroger', '1')
      sessionStorage.setItem('groflo_trip_dismissed', '1')
      localStorage.setItem('groflo_install_dismissed', '1')
      const { result } = setup()

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(localStorage.getItem('ob_name')).toBeNull()
      expect(localStorage.getItem('storeOrderNotified_Kroger')).toBeNull()
      expect(sessionStorage.getItem('groflo_trip_dismissed')).toBeNull()
      expect(localStorage.getItem('groflo_signed_out')).toBe('1')
      // The next person is not counted as the deleted account.
      expect(resetAnalytics).toHaveBeenCalledTimes(1)
      // The phone's own choice is not the account's.
      expect(localStorage.getItem('groflo_install_dismissed')).toBe('1')
    })

    it('drops the check-offs it left waiting to sync', async () => {
      await store.put(waiting)
      const { result } = setup()

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(await store.all()).toEqual([])
    })

    it('forgets the household invites left waiting on the phone', async () => {
      localStorage.setItem(JOIN_CODE_KEY, 'ABC')
      stashShareInvite('INV42', 'Tamika')
      const { result } = setup()

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(localStorage.getItem(JOIN_CODE_KEY)).toBeNull()
      expect(localStorage.getItem(SHARE_INVITE_KEY)).toBeNull()
    })

    it('takes this phone off household nudges', async () => {
      const unsubscribe = vi.fn(async () => true)
      subscribeThisPhone(unsubscribe)
      const { result } = setup()

      await act(async () => { await result.current.handleAccountDeleted() })

      expect(unsubscribe).toHaveBeenCalledTimes(1)
    })
  })

  describe('when the server refuses the sign-out', () => {
    it('this phone keeps taking household nudges: the person is still signed in', async () => {
      logoutStatus = 500
      const unsubscribe = vi.fn(async () => true)
      subscribeThisPhone(unsubscribe)
      const { result, showToast } = setup()

      await act(async () => { await result.current.handleLogout() })

      expect(showToast).toHaveBeenCalledWith("Couldn't sign out. Try again.", 'error')
      expect(unsubscribe).not.toHaveBeenCalled()
    })
  })

  // The Rally sign-out may navigate away, so what it leaves undone stays undone.
  describe('before the Rally sign-out, which may leave the page', () => {
    it('the queued check-offs are already dropped', async () => {
      await store.put(waiting)
      let waitingAtRallySignOut = -1
      setClerkSignOut(async () => { waitingAtRallySignOut = (await store.all()).length })
      const { result } = setup()

      await act(async () => { await result.current.handleLogout() })

      expect(waitingAtRallySignOut).toBe(0)
    })

    it("this phone's push subscription is already dropped", async () => {
      const order: string[] = []
      subscribeThisPhone(async () => { order.push('unsubscribed'); return true })
      setClerkSignOut(async () => { order.push('rally sign-out') })
      const { result } = setup()

      await act(async () => { await result.current.handleLogout() })

      expect(order).toEqual(['unsubscribed', 'rally sign-out'])
    })
  })

  // The real list hook, the real queue and the real request layer; only fetch
  // is stubbed. App.tsx asks the shopper with window.confirm when check-offs
  // cannot be sent; `letThemGo` stands in for that answer.
  describe('a check-off made offline', () => {
    async function shopperWithACheckOffWaiting(letThemGo: () => boolean) {
      setOnline(false)
      const listOptions = {
        currentUserId: 'u7', householdId: 70,
        showToast: vi.fn(), showChimeIn: vi.fn(), typePennyHome: vi.fn(),
        setSwapsByItemId: vi.fn(), lastAdded: [], setLastAdded: vi.fn(), lastSkipped: [], setLastSkipped: vi.fn(),
        setShowReviewSheet: vi.fn(), setShowDoneToast: vi.fn(), setPennyChimeIn: vi.fn(),
        pushModalState: vi.fn(), popModalState: vi.fn(),
      }
      const authOptions = { setScreen: vi.fn(), showToast: vi.fn(), onSignedIn: vi.fn() }
      const r = renderHook(() => {
        const list = useListState(listOptions as never)
        const auth = useAuthState({
          ...authOptions,
          beforeSignOut: async () => (await list.syncPendingToggles()) === 0 || letThemGo(),
        })
        return { list, auth }
      })
      await act(async () => { await r.result.current.list.reloadList() })
      await act(async () => { await r.result.current.list.handleToggle(1) })
      expect(r.result.current.list.pendingToggleCount).toBe(1)
      expect(sentTo('/api/list/1/toggle', 'PATCH')).toBe(0)
      return r
    }

    it('reaches the server before the sign-out does, once the phone is back online', async () => {
      const letThemGo = vi.fn(() => true)
      const r = await shopperWithACheckOffWaiting(letThemGo)
      setOnline(true)

      await act(async () => { await r.result.current.auth.handleLogout() })

      const checkOff = calls.findIndex(c => c.url === '/api/list/1/toggle' && c.method === 'PATCH')
      const signOut = calls.findIndex(c => c.url === '/auth/logout')
      expect(checkOff).toBeGreaterThanOrEqual(0)
      expect(signOut).toBeGreaterThan(checkOff)
      // Nothing would be lost, so nothing is asked.
      expect(letThemGo).not.toHaveBeenCalled()
      expect(replace).toHaveBeenCalledWith('/login')
    })

    it('that the shopper lets go is never sent, even if the phone comes back online before the page reloads', async () => {
      const r = await shopperWithACheckOffWaiting(() => true)

      await act(async () => { await r.result.current.auth.handleLogout() })
      expect(sentTo('/auth/logout', 'POST')).toBe(1)

      setOnline(true)
      await act(async () => {
        window.dispatchEvent(new Event('online'))
        await settle()
      })

      expect(sentTo('/api/list/1/toggle', 'PATCH')).toBe(0)
      expect(r.result.current.list.pendingToggleCount).toBe(0)
      expect(await store.all()).toEqual([])
    })
  })
})
