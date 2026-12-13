// =============================================================================
// useAuthState — Custom hook for sign-in state, handlers, and effects
//
// Rally (Clerk) is the one way into Groflo. This hook holds:
//   - The server's Rally flag from /api/config
//   - The exchange callback: what happens once Rally sign-in completes
//   - Sign-out (Groflo session, then the Rally session)
//   - Login typewriter effect
//   - Online/offline tracking
// =============================================================================

import { useState, useRef, useEffect, useCallback } from 'react'
import { clerkSignOut, setClerkExchangeHandler, setClerkResolving } from '../auth/clerkToken'
import { forgetSignedInUser } from '../auth/userLocalState'
import { clearPendingInvites } from '../auth/pendingLinks'
import { clearOfflineQueue } from '../offlineQueue'
import { forgetThisDevice, thisDeviceEndpoint } from '../householdPush'

/** GET /auth/me for a signed-in user. */
export interface MeResponse {
  logged_in?: boolean
  user_id?: string
  is_admin?: boolean
  auth_methods?: string[]
  name?: string
  login_count?: number
  can_submit_feedback?: boolean
  household_id?: number | null
}

export interface UseAuthStateOptions {
  setScreen: (s: string, replace?: boolean) => void
  showToast: (msg: string, type?: 'success' | 'error') => void
  /**
   * Called with /auth/me once a Rally sign-in has been traded for a Groflo
   * session. The app does here exactly what it does when a page load finds an
   * existing session: load the user, honour any pending invite, pick a screen.
   * It may take a moment (a share link's invite is asked for first); the loading
   * screen stays up until it settles.
   */
  onSignedIn: (me: MeResponse) => void | Promise<void>
  /**
   * Asked before sign-out begins. Sign-out reloads the page, so changes that
   * have not synced yet would be lost: the app sends them here and, if some
   * still cannot go, asks the shopper. False keeps the person signed in.
   */
  beforeSignOut?: () => Promise<boolean>
}

const SIGN_OUT_FAILED = "Couldn't sign out. Try again."

// Login page typewriter messages
export const LOGIN_MESSAGES = [
  "Hi, I'm Penny. I keep your household's shopping list.",
  "Tell me what you need. I'll sort by aisle.",
  "I learn your brand preferences over time.",
  "Share your list with your whole household.",
  "Email me anytime. I'll add it.",
  "Snap a photo of your fridge. I'll spot what's missing.",
]

const SIGN_IN_FAILED = 'Sign-in could not be completed. Try again.'

export function useAuthState(options: UseAuthStateOptions) {
  const { setScreen, showToast, onSignedIn, beforeSignOut } = options

  const [error, setError] = useState('')
  const [checking, setChecking] = useState(true)
  const [isOffline, setIsOffline] = useState(!navigator.onLine)

  // Server-side Rally flag. null until /api/config answers, so the login screen
  // neither flashes "unavailable" nor offers a button the server would refuse.
  const [clerkEnabled, setClerkEnabled] = useState<boolean | null>(null)

  // --- Login typewriter state ---
  const [loginPennyText, setLoginPennyText] = useState('')
  const loginTypingRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  // Stable refs for callbacks to avoid stale closures in effects
  const onSignedInRef = useRef(onSignedIn)
  onSignedInRef.current = onSignedIn
  const showToastRef = useRef(showToast)
  showToastRef.current = showToast
  const setScreenRef = useRef(setScreen)
  setScreenRef.current = setScreen
  const beforeSignOutRef = useRef(beforeSignOut)
  beforeSignOutRef.current = beforeSignOut

  // =========================================================================
  // CONFIG FETCH
  // =========================================================================

  useEffect(() => {
    fetch('/api/config')
      .then(r => (r.ok ? r.json() : null))
      .then((data: { clerk_enabled?: boolean } | null) => {
        setClerkEnabled(Boolean(data?.clerk_enabled))
      })
      // If the server cannot be reached, the exchange could not succeed either.
      .catch(() => setClerkEnabled(false))
  }, [])

  // =========================================================================
  // RALLY SIGN-IN (CLERK) EXCHANGE CALLBACK
  //
  // ClerkSessionExchange posts to /auth/clerk/exchange on its own, outside the
  // React tree this hook lives in. This is how the result gets back here: on
  // success re-check /auth/me (the session cookie is now set) and hand the user
  // to the app; on failure show the server's message, which is written for them.
  // =========================================================================

  useEffect(() => {
    setClerkExchangeHandler((exchangeError?: string) => {
      if (exchangeError) {
        setError(exchangeError)
        setClerkResolving(false)
        return
      }
      fetch('/auth/me')
        .then(r => (r.ok ? r.json() : null))
        .then(async (data: MeResponse | null) => {
          if (!data || data.logged_in === false) {
            setError(SIGN_IN_FAILED)
            return
          }
          setError('')
          // Wait for the app to choose where to land: until it has, the screen is
          // still the login screen, and "resolving" is what keeps it from showing.
          await onSignedInRef.current(data)
        })
        .catch(() => setError(SIGN_IN_FAILED))
        // Only now: the screen has already moved to the list on success.
        .finally(() => setClerkResolving(false))
    })
    return () => setClerkExchangeHandler(null)
  }, [])

  // =========================================================================
  // ONLINE / OFFLINE TRACKING
  // =========================================================================

  useEffect(() => {
    const goOnline = () => setIsOffline(false)
    const goOffline = () => setIsOffline(true)
    window.addEventListener('online', goOnline)
    window.addEventListener('offline', goOffline)
    return () => {
      window.removeEventListener('online', goOnline)
      window.removeEventListener('offline', goOffline)
    }
  }, [])

  // =========================================================================
  // LOGIN TYPEWRITER EFFECT
  // =========================================================================

  const startLoginTypewriter = useCallback((screen: string) => {
    if (screen !== 'login') {
      if (loginTypingRef.current) clearTimeout(loginTypingRef.current)
      return
    }
    let cancelled = false
    let msgIndex = 0
    let charIndex = 0

    const typeMessage = () => {
      if (cancelled) return
      const msg = LOGIN_MESSAGES[msgIndex]
      charIndex++
      setLoginPennyText(msg.slice(0, charIndex))
      if (charIndex < msg.length) {
        loginTypingRef.current = setTimeout(typeMessage, 35)
      } else {
        loginTypingRef.current = setTimeout(() => {
          if (cancelled) return
          msgIndex = (msgIndex + 1) % LOGIN_MESSAGES.length
          charIndex = 0
          setLoginPennyText('')
          loginTypingRef.current = setTimeout(typeMessage, 400)
        }, 4000)
      }
    }
    setLoginPennyText('')
    loginTypingRef.current = setTimeout(typeMessage, 300)
    return () => {
      cancelled = true
      if (loginTypingRef.current) clearTimeout(loginTypingRef.current)
    }
  }, [])

  // =========================================================================
  // SIGN OUT
  //
  // Order matters. Changes not yet synced go first (beforeSignOut): the reload
  // below would lose them, so the shopper chooses before any are dropped. Then
  // the Groflo session: unless the server answers that it ended (a 2xx), the
  // cookie may still be good, so stay put, change nothing and say so. Then the Rally
  // session — without that, the next "Continue with Rally" on a shared device
  // would sign the same person straight back in. Only then the login screen.
  //
  // Once the Groflo session has ended, what this browser kept for the person
  // (userLocalState.ts) and the household invites a visitor left waiting are
  // forgotten, so the next person to sign in on a shared device inherits
  // neither, and this browser drops its push subscription, so it takes no
  // household nudges (the sign-out request names it, so the server removes this
  // device and no other). That is done before the Rally sign-out, which may
  // leave the page. Last, /login is loaded afresh, so nothing held in memory
  // survives either: not the admin menu or the list (FIX_LIST row 25).
  // A deleted account skips the unsynced-changes question and /auth/logout:
  // the server already ended its session.
  //
  // Nothing here can loop: ClerkSessionExchange exchanges automatically once
  // per Clerk session, and that session is either gone or already spent. The
  // device is also marked signed out (userLocalState.ts), so even a tab that
  // never exchanged this Rally session waits for "Continue with Rally".
  // =========================================================================

  const loggingOutRef = useRef(false)

  // signOut ends the Groflo session first unless the server already has (a
  // deleted account: its sessions are gone and its cookie cleared, so a
  // network blip on /auth/logout must not leave it on screen, still signed in
  // to Rally).
  const signOut = async (grofloSessionEnded: boolean) => {
    if (loggingOutRef.current) return
    loggingOutRef.current = true
    try {
      if (!grofloSessionEnded) {
        if (beforeSignOutRef.current && !(await beforeSignOutRef.current())) return
        let ended = false
        try {
          const res = await fetch('/auth/logout', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ endpoint: await thisDeviceEndpoint() }),
          })
          ended = res.ok
        } catch {
          // Unreachable server: the session may still be good.
        }
        if (!ended) {
          showToastRef.current(SIGN_OUT_FAILED, 'error')
          return
        }
      }
      forgetSignedInUser()
      await forgetThisDevice()
      clearPendingInvites()
      // Check-offs waiting to sync belong to this account; the next person must not send them.
      await clearOfflineQueue()
      await clerkSignOut()
      setError('')
      setScreenRef.current('login', true)
      window.location.replace('/login')
    } finally {
      loggingOutRef.current = false
    }
  }

  const handleLogout = () => signOut(false)
  const handleAccountDeleted = () => signOut(true)

  return {
    error, setError,
    checking, setChecking,
    isOffline,
    clerkEnabled,
    loginPennyText,
    handleLogout,
    handleAccountDeleted,
    startLoginTypewriter,
  }
}
