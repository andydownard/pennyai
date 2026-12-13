// =============================================================================
// Centralized API layer
//
// Exports fetchAPI (returns JSON or null) and fetchAction (returns {ok, status})
// with automatic 401 session expiry handling.
// =============================================================================

import { clerkActive, getClerkToken } from './auth/clerkToken'

type SessionExpiredHandler = () => void

let onSessionExpired: SessionExpiredHandler = () => {}

/** Register a callback for 401 session expiry. Call once at app init. */
export function setSessionExpiredHandler(handler: SessionExpiredHandler) {
  onSessionExpired = handler
}

/**
 * Attach the Rally (Clerk) session token as a Bearer header when a token is
 * available.
 *
 * In a build without Rally configured this returns the caller's options object
 * UNCHANGED — not a copy — and never awaits a getter. A caller-supplied
 * Authorization header is never overwritten.
 */
async function withAuthHeader(options?: RequestInit): Promise<RequestInit | undefined> {
  if (!clerkActive()) return options

  const headers = new Headers(options?.headers)
  if (headers.has('Authorization')) return options

  const token = await getClerkToken()
  if (!token) return options

  headers.set('Authorization', `Bearer ${token}`)
  return { ...options, headers }
}

/**
 * Fetch wrapper that returns parsed JSON on success, or null on failure.
 * Automatically calls onSessionExpired on 401.
 */
export async function fetchAPI<T = Record<string, unknown>>(
  url: string,
  options?: RequestInit,
): Promise<T | null> {
  let res: Response
  try {
    res = await fetch(url, await withAuthHeader(options))
  } catch {
    return null // network error
  }
  if (res.status === 401) { onSessionExpired(); return null }
  if (!res.ok) return null
  try {
    return await res.json()
  } catch {
    return null // invalid JSON
  }
}

/**
 * newAttemptKey names one attempt of a money action (Cash out, Start
 * payout) for the server's idempotency check. Keep it until the server
 * answers; a retry after no answer reuses it.
 */
export function newAttemptKey(): string {
  const c = globalThis.crypto as Crypto | undefined
  if (c?.randomUUID) return c.randomUUID()
  return `k-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
}

export interface ActionResult {
  ok: boolean
  status: number
  error?: string
  /** The JSON body of a successful answer, only when readBody was asked for. */
  data?: unknown
}

/**
 * Fetch wrapper for actions (delete, clear, etc.). Returns { ok, status,
 * error? }, plus the JSON body as data when readBody is set. Status 0 means
 * the request never got an answer. Automatically calls onSessionExpired on 401.
 */
export async function fetchAction(
  url: string,
  options?: RequestInit,
  { quiet401 = false, readBody = false }: { quiet401?: boolean; readBody?: boolean } = {},
): Promise<ActionResult> {
  let res: Response
  try {
    res = await fetch(url, await withAuthHeader(options))
  } catch {
    return { ok: false, status: 0, error: 'Network error' }
  }
  if (res.status === 401) {
    if (!quiet401) onSessionExpired()
    return { ok: false, status: 401 }
  }
  if (!res.ok) {
    const errData = await res.json().catch(() => null)
    return { ok: false, status: res.status, error: errData?.error || `Error ${res.status}` }
  }
  if (!readBody) return { ok: true, status: res.status }
  let data: unknown
  try { data = await res.json() } catch { data = undefined }
  return { ok: true, status: res.status, data }
}

export interface FetchResult<T = unknown> {
  ok: boolean
  status: number // 0 when the request never reached the server
  data: T | null // the parsed body, success or error; null when there is none
}

/**
 * Fetch wrapper for a caller that needs both the status and the body, on
 * success and on an error answer (a 409 carries the server's current state).
 * Calls onSessionExpired on 401.
 */
export async function fetchResult<T = unknown>(url: string, options?: RequestInit): Promise<FetchResult<T>> {
  let res: Response
  try {
    res = await fetch(url, await withAuthHeader(options))
  } catch {
    return { ok: false, status: 0, data: null }
  }
  if (res.status === 401) {
    onSessionExpired()
    return { ok: false, status: 401, data: null }
  }
  const data = (await res.json().catch(() => null)) as T | null
  return { ok: res.ok, status: res.status, data }
}
