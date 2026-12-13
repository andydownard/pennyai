// One pending deposit attempt per browser tab, kept in sessionStorage so its
// Idempotency-Key survives leaving the page, Stripe's round trip and a
// remount. Paying the same amount for the same deal again reuses the key, so
// the server returns the same Checkout session instead of a second one; a
// different amount, deal or brand starts a new attempt. The server still
// decides what is charged and credited.

export interface DepositAttempt {
  brand: string
  key: string
  cents: number
  dealId: number
  at: number // when the attempt began (ms); Checkout sessions last a day
}

const STORE_KEY = 'groflo_brand_deposit_attempt'
const MAX_AGE_MS = 23 * 3600 * 1000

type Store = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> | null

function read(store: Store): DepositAttempt | null {
  try {
    const raw = store?.getItem(STORE_KEY)
    const a = raw ? (JSON.parse(raw) as DepositAttempt) : null
    return a && typeof a.key === 'string' && typeof a.brand === 'string' ? a : null
  } catch {
    return null
  }
}

// attemptFor returns the pending attempt for this brand, amount and deal, or
// starts and stores a new one.
export function attemptFor(store: Store, brand: string, cents: number, dealId: number, newKey: () => string, now = Date.now()): DepositAttempt {
  const prev = read(store)
  if (prev && prev.brand === brand && prev.cents === cents && prev.dealId === dealId && now - prev.at < MAX_AGE_MS) return prev
  const next = { brand, key: newKey(), cents, dealId, at: now }
  try {
    store?.setItem(STORE_KEY, JSON.stringify(next))
  } catch {
    // Without storage the key still covers this page's retries.
  }
  return next
}

// clearAttempt forgets the pending attempt once it is done (credited), only
// if it is still the one named.
export function clearAttempt(store: Store, key: string): void {
  try {
    if (read(store)?.key === key) store?.removeItem(STORE_KEY)
  } catch {
    // Nothing to clear.
  }
}

// sessionStore is the tab's sessionStorage, or null where it cannot be used.
export function sessionStore(): Store {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage : null
  } catch {
    return null
  }
}
