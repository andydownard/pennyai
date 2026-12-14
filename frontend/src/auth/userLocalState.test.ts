// FIX_LIST row 25: on a shared phone the next person must not inherit the last
// one's local state. Sign-out forgets what this browser kept for the person
// signed in, and keeps what belongs to the device or to a signed-out visitor.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

const reset = vi.fn()
vi.mock('posthog-js', () => ({ default: { __loaded: true, reset, capture: vi.fn(), identify: vi.fn() } }))

import { allowSignIn, forgetLeftoversAfterSignOut, forgetSignedInUser, signedOutHere } from './userLocalState'

// Keys the app writes for the signed-in person (App.tsx, useChatState, useSwapState,
// OnboardingOverlay).
const PERSONAL = [
  'has_added_items',
  'ob_name', 'ob_share', 'ob_swaps', 'ob_link_email', 'ob_diet',
  'nps_dismissed_at', 'nps_dismissed',
  'penny_session_count', 'penny_invite_prompt', 'penny_invite_prompt_count',
  'groflo_pending_nudge_dismissed_cents',
  'groflo_first_swap',
  'onboarding_complete',
  'groflo_trip_id',
  'storeOrderNotified_Kroger', 'storeOrderNotified_Trader Joe\'s',
]

describe('forgetSignedInUser', () => {
  beforeEach(async () => {
    localStorage.clear()
    sessionStorage.clear()
    // A reset an earlier test started lands once its import settles.
    await vi.dynamicImportSettled()
    await new Promise(r => setTimeout(r, 0))
    reset.mockClear()
  })
  afterEach(() => vi.restoreAllMocks())

  it('removes every key kept for the signed-in person', () => {
    for (const k of PERSONAL) localStorage.setItem(k, '1')
    sessionStorage.setItem('groflo_trip_dismissed', '1')

    forgetSignedInUser()

    for (const k of PERSONAL) expect(localStorage.getItem(k), k).toBeNull()
    expect(sessionStorage.getItem('groflo_trip_dismissed')).toBeNull()
  })

  it('keeps the device\'s own choices, a visitor\'s links and the Rally exchange guard', () => {
    localStorage.setItem('groflo_install_dismissed', '1')
    localStorage.setItem('referral_code', 'ABC')
    sessionStorage.setItem('groflo_redirect', '/earnings')
    sessionStorage.setItem('groflo.clerk_exchanged:sess_1', '1')
    localStorage.setItem('ob_name', '1')

    forgetSignedInUser()

    expect(localStorage.getItem('groflo_install_dismissed')).toBe('1')
    expect(localStorage.getItem('referral_code')).toBe('ABC')
    expect(sessionStorage.getItem('groflo_redirect')).toBe('/earnings')
    // Without the guard, a Rally session that outlived sign-out would be
    // exchanged again and sign the person straight back in.
    expect(sessionStorage.getItem('groflo.clerk_exchanged:sess_1')).toBe('1')
    expect(localStorage.getItem('ob_name')).toBeNull()
  })

  it('ends the analytics identity, so the next person is a new visitor', async () => {
    forgetSignedInUser()
    await vi.waitFor(() => expect(reset).toHaveBeenCalledTimes(1))
  })

  it('never throws when storage is blocked', () => {
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => { throw new Error('blocked') })
    vi.spyOn(Storage.prototype, 'key').mockImplementation(() => { throw new Error('blocked') })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('blocked') })
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('blocked') })
    expect(() => forgetSignedInUser()).not.toThrow()
    expect(() => forgetLeftoversAfterSignOut()).not.toThrow()
    expect(() => allowSignIn()).not.toThrow()
    expect(signedOutHere()).toBe(false)
  })

  // A response that lands after sign-out, before the page reloads, can write a
  // flag back. The device stays marked signed out, and the next page load
  // clears the person's keys again before anything reads them.
  it('marks the device signed out, and the next page load clears late writes again', () => {
    forgetSignedInUser()
    expect(signedOutHere()).toBe(true)
    localStorage.setItem('ob_name', '1')
    localStorage.setItem('has_added_items', '1')

    forgetLeftoversAfterSignOut()

    expect(localStorage.getItem('ob_name')).toBeNull()
    expect(localStorage.getItem('has_added_items')).toBeNull()
    expect(signedOutHere()).toBe(true)
  })

  it('a page load where nobody signed out touches nothing', () => {
    localStorage.setItem('ob_name', '1')
    forgetLeftoversAfterSignOut()
    expect(localStorage.getItem('ob_name')).toBe('1')
  })

  it('a deliberate sign-in starts clean and lifts the mark', () => {
    forgetSignedInUser()
    localStorage.setItem('ob_share', '1') // written late, by another tab
    localStorage.setItem('groflo_install_dismissed', '1')

    allowSignIn()

    expect(localStorage.getItem('ob_share')).toBeNull()
    expect(localStorage.getItem('groflo_install_dismissed')).toBe('1')
    expect(signedOutHere()).toBe(false)
  })
})
