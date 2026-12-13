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
// Kept on purpose:
//   groflo_install_dismissed        the device's answer to the install sheet
//   referral_code, groflo_redirect  a signed-out visitor's link (pendingLinks.ts)
//   groflo.clerk_exchanged:*        the Rally exchange guard (ClerkSessionExchange);
//                                   without it a Rally session that outlived
//                                   sign-out would sign the person back in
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
]

// localStorage key prefixes that belong to the signed-in person (one key per store).
const USER_KEY_PREFIXES = ['storeOrderNotified_']

// sessionStorage keys that belong to the signed-in person.
const USER_SESSION_KEYS = ['groflo_trip_dismissed']

/** Forget everything this browser kept for the person who is signing out. */
export function forgetSignedInUser(): void {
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
  resetAnalytics()
}
