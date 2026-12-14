// One pending deposit attempt per tab: its Idempotency-Key survives a remount
// and Stripe's round trip, so paying again for the same thing never opens a
// second Checkout session.
import { describe, it, expect, afterEach } from 'vitest'
import { attemptFor, clearAttempt, sessionStore } from './depositAttempt'

const store = () => {
  const m = new Map<string, string>()
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), m }
}
let n = 0
const key = () => `key-${++n}`
const HOUR = 3600 * 1000

describe('attemptFor and clearAttempt', () => {
  it('keeps one key for the same brand, amount and deal across remounts', () => {
    const s = store()
    const a = attemptFor(s, '7', 10000, 42, key, 1000)
    expect(attemptFor(s, '7', 10000, 42, key, 2000).key).toBe(a.key)
    expect(attemptFor(s, '7', 5000, 42, key, 3000).key).not.toBe(a.key)
  })

  it('starts a new attempt for another brand or deal, or a day later', () => {
    const s = store()
    const a = attemptFor(s, '7', 10000, 42, key, 0)
    expect(attemptFor(s, '8', 10000, 42, key, 1).key).not.toBe(a.key)
    const b = attemptFor(s, '8', 10000, 43, key, 2)
    expect(attemptFor(s, '8', 10000, 43, key, 2 + 24 * HOUR).key).not.toBe(b.key)
  })

  it('stops reusing a key before Stripe expires its day-long Checkout session', () => {
    const s = store()
    const a = attemptFor(s, '7', 10000, 42, key, 0)
    expect(attemptFor(s, '7', 10000, 42, key, 23 * HOUR - 1).key).toBe(a.key)
    expect(attemptFor(s, '7', 10000, 42, key, 23 * HOUR).key).not.toBe(a.key)
  })

  it('forgets a credited attempt, only if it is still the one named', () => {
    const s = store()
    const a = attemptFor(s, '7', 10000, 42, key, 0)
    clearAttempt(s, 'other')
    expect(attemptFor(s, '7', 10000, 42, key, 1).key).toBe(a.key)
    clearAttempt(s, a.key)
    expect(attemptFor(s, '7', 10000, 42, key, 2).key).not.toBe(a.key)
  })

  it('starts over when the stored attempt is unreadable', () => {
    const s = store()
    s.m.set('groflo_brand_deposit_attempt', '{not json')
    const a = attemptFor(s, '7', 10000, 42, key, 0)
    expect(a.key).toMatch(/^key-/)
    expect(attemptFor(s, '7', 10000, 42, key, 1).key).toBe(a.key)
    s.m.set('groflo_brand_deposit_attempt', JSON.stringify({ brand: '7', cents: 10000, dealId: 42, at: 0 }))
    const b = attemptFor(s, '7', 10000, 42, key, 2).key
    expect(b).toMatch(/^key-/)
    expect(b).not.toBe(a.key)
  })

  it('works without storage, or when storage refuses to save', () => {
    expect(attemptFor(null, '7', 10000, 42, key, 0).key).toMatch(/^key-/)
    expect(() => clearAttempt(null, 'k')).not.toThrow()
    const full = { getItem: () => null, setItem: () => { throw new Error('QuotaExceededError') }, removeItem: () => {} }
    expect(attemptFor(full, '7', 10000, 42, key, 0).key).toMatch(/^key-/)
  })
})

describe('sessionStore', () => {
  const real = Object.getOwnPropertyDescriptor(window, 'sessionStorage')
  afterEach(() => {
    if (real) Object.defineProperty(window, 'sessionStorage', real)
  })

  it("is the tab's sessionStorage", () => {
    expect(sessionStore()).toBe(window.sessionStorage)
  })

  it('is null where the browser blocks storage, so Add funds still works', () => {
    Object.defineProperty(window, 'sessionStorage', { configurable: true, get: () => { throw new Error('SecurityError') } })
    expect(sessionStore()).toBeNull()
  })
})
