// =============================================================================
// pendingLinks — where a visitor was going before they had to sign in.
//
// Sign-in happens on the Rally primary, so the browser leaves Groflo and comes
// back. React state does not survive that trip. Everything a signed-out visitor
// was on their way to is therefore kept in web storage and read back once the
// session exists:
//
//   /join/<code>     household invite   localStorage  groflo_join_code
//   /r/<code>        Share & Earn link  localStorage  referral_code
//   /shared/<code>   shared list invite localStorage  groflo_share_invite (+ _name)
//   any app screen   deep link          sessionStorage groflo_redirect
//
// The same landing rule runs whether the session was found on page load or was
// just created by the Rally exchange, so both paths end in the same place.
//
// A household invite is only ever OFFERED here, as the join prompt. Nothing in
// this module (or its caller) posts /api/join: joining moves a person out of
// the household they are in, so the person taps first.
// =============================================================================

export const JOIN_CODE_KEY = 'groflo_join_code'
export const REFERRAL_CODE_KEY = 'referral_code'
export const SHARE_INVITE_KEY = 'groflo_share_invite'
export const SHARE_NAME_KEY = 'groflo_share_name'
export const REDIRECT_KEY = 'groflo_redirect'

function safeGet(storage: Storage, key: string): string | null {
  try {
    return storage.getItem(key)
  } catch {
    return null
  }
}

function safeSet(storage: Storage, key: string, value: string) {
  try {
    storage.setItem(key, value)
  } catch {
    // Storage blocked: the link is lost, the app still works.
  }
}

function safeRemove(storage: Storage, key: string) {
  try {
    storage.removeItem(key)
  } catch {
    // Ignore: see safeSet.
  }
}

/**
 * Remember a /join/<code> or /r/<code> link. Returns which kind was stored, or
 * null when the path is neither.
 */
export function stashInviteLink(pathname: string): 'join' | 'referral' | null {
  const join = pathname.match(/^\/join\/(.+)$/)
  if (join) {
    safeSet(localStorage, JOIN_CODE_KEY, join[1])
    return 'join'
  }
  const referral = pathname.match(/^\/r\/(.+)$/)
  if (referral) {
    safeSet(localStorage, REFERRAL_CODE_KEY, referral[1])
    return 'referral'
  }
  return null
}

/** Remember a shared list's household invite for the prompt after sign-in. */
export function stashShareInvite(inviteCode: string, sharerName: string) {
  safeSet(localStorage, SHARE_INVITE_KEY, inviteCode)
  safeSet(localStorage, SHARE_NAME_KEY, sharerName)
}

/** Keep a /join code the person has not yet answered: the join did not go through. */
export function stashJoinCode(code: string) {
  safeSet(localStorage, JOIN_CODE_KEY, code)
}

/** The person has answered the join prompt (or it can never work): drop the code. */
export function forgetJoinCode() {
  safeRemove(localStorage, JOIN_CODE_KEY)
}

/**
 * Forget every household invite a signed-out visitor left waiting. Run at
 * sign-out so the next person to sign in on a shared device is not offered
 * someone else's invite. A remembered deep link is not an invite and stays.
 */
export function clearPendingInvites() {
  safeRemove(localStorage, JOIN_CODE_KEY)
  safeRemove(localStorage, SHARE_INVITE_KEY)
  safeRemove(localStorage, SHARE_NAME_KEY)
}

export type PromptSource = 'join_link' | 'share_link'

/**
 * Which kind of invite consumeLanding would offer next, without consuming it.
 * Mirrors its order (a shared-list invite first). For measurement only.
 */
export function pendingPromptSource(): PromptSource | null {
  if (safeGet(localStorage, SHARE_INVITE_KEY)) return 'share_link'
  if (safeGet(localStorage, JOIN_CODE_KEY)) return 'join_link'
  return null
}

export type ReferralOutcome = 'none' | 'done' | 'kept'

let referralInFlight: Promise<ReferralOutcome> | null = null

/**
 * Claim the Share & Earn code a visitor arrived with. The code is dropped once
 * the server has answered for good (2xx, or a 4xx that will not change) and
 * kept for the next sign-in when the answer may change: no connection, 429, 5xx.
 * The server's claim is idempotent, so a repeat is safe; two calls at once share
 * one request.
 */
export function claimPendingReferral(
  fetcher: (url: string, init: RequestInit) => Promise<Response>,
): Promise<ReferralOutcome> {
  if (referralInFlight) return referralInFlight
  const code = safeGet(localStorage, REFERRAL_CODE_KEY)
  if (!code) return Promise.resolve('none')
  const claim = (async (): Promise<ReferralOutcome> => {
    try {
      const res = await fetcher('/api/referral/claim', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code }),
      })
      const final = res.ok || (res.status >= 400 && res.status < 500 && res.status !== 429)
      if (!final) return 'kept'
      safeRemove(localStorage, REFERRAL_CODE_KEY)
      return 'done'
    } catch {
      return 'kept'
    }
  })()
  referralInFlight = claim.finally(() => { referralInFlight = null })
  return referralInFlight
}

/**
 * A signed-out visitor asked for `pathname`. If it is a real app screen (not
 * the login screen itself), remember it for after sign-in.
 */
export function rememberDestination<S extends string>(
  pathname: string,
  pathToScreen: Record<string, S>,
  signedOutScreens: readonly S[],
) {
  const resolved = pathToScreen[pathname]
  if (resolved && !signedOutScreens.includes(resolved)) {
    safeSet(sessionStorage, REDIRECT_KEY, pathname)
  }
}

export interface Landing<S extends string> {
  screen: S
  /** Set when a household invite is waiting (shared list or /join link): show the join prompt on home. */
  joinPrompt?: { code: string; name: string }
}

/**
 * Where a newly signed-in user lands. Consumes what it reads, so calling it
 * twice cannot show the join prompt twice.
 *
 *   1. a pending shared-list invite → home, with the join prompt
 *   2. a pending /join link → home, with the join prompt (the person is asked)
 *   3. the URL itself, when it names an app screen
 *   4. the destination remembered before sign-in
 *   5. home
 */
export function consumeLanding<S extends string>(
  pathname: string,
  pathToScreen: Record<string, S>,
  signedOutScreens: readonly S[],
  home: S,
): Landing<S> {
  const shareInvite = safeGet(localStorage, SHARE_INVITE_KEY)
  if (shareInvite) {
    const name = safeGet(localStorage, SHARE_NAME_KEY) || ''
    safeRemove(localStorage, SHARE_INVITE_KEY)
    safeRemove(localStorage, SHARE_NAME_KEY)
    return { screen: home, joinPrompt: { code: shareInvite, name } }
  }

  // A /join link names no one; the prompt says "Shop together!" and asks first.
  // If a shared-list invite was also waiting, it went first and this waits.
  const joinCode = safeGet(localStorage, JOIN_CODE_KEY)
  if (joinCode) {
    safeRemove(localStorage, JOIN_CODE_KEY)
    return { screen: home, joinPrompt: { code: joinCode, name: '' } }
  }

  const here = pathToScreen[pathname]
  if (here && !signedOutScreens.includes(here)) {
    return { screen: here }
  }

  const redirect = safeGet(sessionStorage, REDIRECT_KEY)
  if (redirect) {
    safeRemove(sessionStorage, REDIRECT_KEY)
    return { screen: pathToScreen[redirect] || home }
  }

  return { screen: home }
}
