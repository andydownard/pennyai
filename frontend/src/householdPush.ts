// =============================================================================
// Web push helpers for household nudges (FIX_LIST build requirement 8; the
// server side is household_push.go). Shared by the Household nudges switch and
// sign-out.
// =============================================================================

/** Whether this browser can take web push at all. */
export function pushSupported(): boolean {
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window
}

/** The server's VAPID public key (base64url) as the bytes PushManager.subscribe takes. */
export function keyBytes(base64url: string): Uint8Array<ArrayBuffer> {
  const b64 = base64url.replace(/-/g, '+').replace(/_/g, '/')
  return Uint8Array.from(atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4)), c => c.charCodeAt(0))
}

/** Whether a subscription's key (PushSubscription.options.applicationServerKey) is this key. */
export function sameKey(key: ArrayBuffer | null | undefined, want: Uint8Array): boolean {
  const have = key ? new Uint8Array(key) : new Uint8Array()
  return have.length === want.length && have.every((v, i) => v === want[i])
}

/**
 * How the app names this device to the server: the SHA-256 of its push
 * endpoint, hex. The endpoint is a capability URL and must never travel in a
 * URL, where logs and error reports would keep it.
 */
export async function deviceHash(endpoint: string): Promise<string> {
  const sum = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint))
  return Array.from(new Uint8Array(sum), b => b.toString(16).padStart(2, '0')).join('')
}

/** This browser's push subscription, if it has one. Never throws, never waits for a worker. */
async function thisSubscription(): Promise<PushSubscription | null> {
  if (!pushSupported()) return null
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    return (await reg?.pushManager.getSubscription()) ?? null
  } catch {
    return null
  }
}

/** Sign-out: this browser's push endpoint ('' when none), so the server removes this device only. */
export async function thisDeviceEndpoint(): Promise<string> {
  return (await thisSubscription())?.endpoint ?? ''
}

/** Sign-out: this browser drops its push subscription, so it takes no household nudges for anyone. Never throws. */
export async function forgetThisDevice(): Promise<void> {
  await (await thisSubscription())?.unsubscribe().catch(() => false)
}
