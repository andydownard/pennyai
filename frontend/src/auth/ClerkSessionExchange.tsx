// =============================================================================
// ClerkSessionExchange — trades a Clerk session for a Groflo session.
//
// Renders nothing. When Clerk reports a signed-in session this posts to
// /auth/clerk/exchange automatically, exactly once per Clerk session id.
//
// "Exactly once" is enforced with a sessionStorage key, NOT React state:
//   - React state does not survive StrictMode's deliberate double mount, so a
//     state-only guard would post twice in development
//   - CLAUDE.md forbids relying on React state alone for a one-shot prompt
//
// The key is written BEFORE the request, so a double mount in the same tick
// cannot slip a second POST through. On failure the key is removed so a later
// reload can retry.
//
// The guard is also what keeps sign-out stable. Signing out ends the Clerk
// session, so there is nothing to exchange; and if ending it failed, the key
// for that session is still set, so nothing signs the user back in behind
// their back. After the automatic attempt, an exchange happens only when the
// user asks for one (runClerkExchange, from the login screen).
// =============================================================================

import { useEffect } from 'react'
import { useAuth } from '@clerk/clerk-react'
import { fetchAction } from '../api'
import {
  notifyClerkExchanged,
  setClerkExchangePending,
  setClerkExchangeRunner,
  setClerkResolving,
} from './clerkToken'
import { signedOutHere } from './userLocalState'

const RETRIES = 3
const RETRY_DELAY_MS = 400
const GUARD_PREFIX = 'groflo.clerk_exchanged:'

function readGuard(key: string): boolean {
  try {
    return sessionStorage.getItem(key) !== null
  } catch {
    // Private mode / blocked storage: treat as "not yet exchanged". Worst case
    // is a repeat POST, which the server handles idempotently.
    return false
  }
}

function writeGuard(key: string) {
  try {
    sessionStorage.setItem(key, String(Date.now()))
  } catch {
    // Ignore: see readGuard.
  }
}

function clearGuard(key: string) {
  try {
    sessionStorage.removeItem(key)
  } catch {
    // Ignore: see readGuard.
  }
}

// One request at a time, whoever asks. Module-level so a remount (StrictMode)
// or a tap during the automatic attempt joins the request already in flight.
let inFlight: Promise<void> | null = null

function exchange(guardKey: string): Promise<void> {
  if (inFlight) return inFlight
  writeGuard(guardKey) // claim the slot first — defeats the double mount
  setClerkExchangePending(true)
  inFlight = (async () => {
    try {
      // fetchAction attaches the Clerk Bearer header and reports the server's
      // own error text, which the 409 copy is written for.
      // Right after Rally sends the user back, Clerk's token may not be ready:
      // the first request then has no Bearer header and gets a 401 (or never
      // reaches the server). Try a few times before telling the user; the 401
      // is quiet so it does not read as an expired session.
      let result = await fetchAction('/auth/clerk/exchange', { method: 'POST' }, { quiet401: true })
      for (let i = 0; i < RETRIES && (result.status === 401 || result.status === 0); i++) {
        await new Promise(r => setTimeout(r, RETRY_DELAY_MS))
        result = await fetchAction('/auth/clerk/exchange', { method: 'POST' }, { quiet401: true })
      }
      if (result.ok) {
        notifyClerkExchanged()
        return
      }
      // Let a later reload, or the user, try again.
      clearGuard(guardKey)
      notifyClerkExchanged(result.error || 'Sign-in could not be completed. Try again.')
    } finally {
      inFlight = null
      setClerkExchangePending(false)
    }
  })()
  return inFlight
}

export function ClerkSessionExchange() {
  const { isLoaded, isSignedIn, sessionId } = useAuth()

  useEffect(() => {
    if (!isLoaded) return
    if (!isSignedIn || !sessionId) {
      // No Rally session: the login screen is the right thing to show.
      setClerkResolving(false)
      return
    }

    const guardKey = GUARD_PREFIX + sessionId
    setClerkExchangeRunner(() => exchange(guardKey))
    if (readGuard(guardKey) || signedOutHere()) {
      // Already exchanged once in this tab, or the last person signed out on
      // this device (a Rally session can outlive that, even in a fresh tab):
      // nothing happens automatically, so stop waiting. A tap still signs in.
      setClerkResolving(false)
    } else {
      // The exchange handler clears "resolving" once the user is in the app.
      void exchange(guardKey)
    }

    return () => setClerkExchangeRunner(null)
  }, [isLoaded, isSignedIn, sessionId])

  return null
}

export default ClerkSessionExchange
