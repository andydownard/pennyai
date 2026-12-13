// =============================================================================
// userLocalState — what this browser keeps for the person signed in, and the
// sign-out step that lets go of it (FIX_LIST row 25).
//
// On a shared phone the next person must not inherit the last one's answers to
// Penny's onboarding questions, dismissed prompts, first-swap celebration,
// prompt counters or analytics identity. Sign-out (useAuthState) calls
// forgetSignedInUser once the Groflo session has ended, then loads /login
// afresh, which also drops everything held in memory.
//
// It also marks the device signed out (groflo_signed_out) until someone signs
// in on purpose (allowSignIn, from "Continue with Rally"). While the mark is set:
//   - ClerkSessionExchange does not trade a Rally session on its own, so a Rally
//     session that outlived sign-out (Clerk not mounted, a fresh tab) never signs
//     the person back in on reload;
//   - every page load clears the person's keys again (forgetLeftoversAfterSignOut),
//     so a response that landed after sign-out and wrote a flag back before the
//     reload counts for nothing.
//
// Kept on purpose:
//   groflo_install_dismissed        the device's answer to the install sheet
//   referral_code, groflo_redirect  a signed-out visitor's link (pendingLinks.ts)
//   groflo.clerk_exchanged:*        the per-tab Rally exchange guard
// Waiting household invites are cleared by clearPendingInvites (pendingLinks.ts).
//
// A new key that belongs to the signed-in person goes in these lists.
// =============================================================================

import { resetAnalytics } from '../analytics'

// localStorage keys that belong to the signed-in person.
const USER_KEYS = [
  'has_added_items',
  'ob_name', 'ob_share', 'ob_swaps', 'ob_link_email', 'ob_diet',
  'nps_dismissed_at', 'nps_dismissed',
  'penny_session_count', 'penny_invite_prompt', 'penny_invite_prompt_count',
  'groflo_pending_nudge_dismissed_cents',
  'groflo_first_swap',
  'onboarding_complete',
  'groflo_trip_id', // the trip the next receipt proves (tripStore.ts)
]

// localStorage key prefixes that belong to the signed-in person (one key per store).
const USER_KEY_PREFIXES = ['storeOrderNotified_']

// sessionStorage keys that belong to the signed-in person.
const USER_SESSION_KEYS = ['groflo_trip_dismissed']

// The device's mark that its last person signed out (see above).
const SIGNED_OUT_KEY = 'groflo_signed_out'

function clearUserKeys(): void {
  try {
    const keys = [...USER_KEYS]
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i)
      if (key && USER_KEY_PREFIXES.some(p => key.startsWith(p))) keys.push(key)
    }
    for (const key of keys) localStorage.removeItem(key)
  } catch {
    // Storage blocked: nothing was kept there.
  }
  try {
    for (const key of USER_SESSION_KEYS) sessionStorage.removeItem(key)
  } catch {
    // Ignore: see above.
  }
}

/** Forget everything this browser kept for the person who is signing out. */
export function forgetSignedInUser(): void {
  try {
    localStorage.setItem(SIGNED_OUT_KEY, '1')
  } catch {
    // Storage blocked: there is nothing to forget either.
  }
  clearUserKeys()
  resetAnalytics()
}

/** True while the last person on this device signed out and nobody has signed in since. */
export function signedOutHere(): boolean {
  try {
    return localStorage.getItem(SIGNED_OUT_KEY) === '1'
  } catch {
    return false
  }
}

/** At page load, before anything reads a key: clear the last person's keys again. */
export function forgetLeftoversAfterSignOut(): void {
  if (signedOutHere()) clearUserKeys()
}

/** A deliberate sign-in ("Continue with Rally"): start clean and lift the sign-out mark. */
export function allowSignIn(): void {
  clearUserKeys()
  try {
    localStorage.removeItem(SIGNED_OUT_KEY)
  } catch {
    // Ignore: see clearUserKeys.
  }
}
