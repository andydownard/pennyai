// The brand portal (frontend-brand) has no test runner of its own, so the
// words of its deal (campaign) page are tested from here. The server works out
// every amount and count; these helpers only write them.
import { describe, it, expect } from 'vitest'
import { formatCents, formatChange } from '../../frontend-brand/src/money'
import {
  statementRow, formatWhen, billingLine, campaignBanner, paymentNotice, resultFigures, swapPreview, formatReceiptBy,
  type StatementLine,
} from '../../frontend-brand/src/campaign'
import { countText, rateText } from '../../frontend-brand/src/counts'
import { attemptFor, clearAttempt } from '../../frontend-brand/src/depositAttempt'

const line = (l: Partial<StatementLine>): StatementLine => ({
  kind: 'accepted', acceptance_id: 82, created_at: '2026-12-12T17:42:00Z',
  fee_cents: 0, held_cents: 0, paid_cents: 0, released_cents: 0, change_cents: 0, ...l,
})

describe('brand portal money', () => {
  it('writes dollars with thousands and a minus sign', () => {
    expect(formatCents(0)).toBe('$0.00')
    expect(formatCents(150)).toBe('$1.50')
    expect(formatCents(125000)).toBe('$1,250.00')
    expect(formatCents(-350)).toBe('−$3.50')
  })

  it('signs a change to funds', () => {
    expect(formatChange(100)).toBe('+$1.00')
    expect(formatChange(-550)).toBe('−$5.50')
    expect(formatChange(0)).toBe('$0.00')
  })
})

describe('brand portal statement rows', () => {
  it('names the fee and the hold of an acceptance', () => {
    expect(statementRow(line({ kind: 'accepted', fee_cents: 150, held_cents: 400, change_cents: -550 }))).toEqual({
      event: 'Swap accepted', note: '#82 · $1.50 fee · $4.00 held', change: '−$5.50', tone: 'debit',
    })
  })

  it('shows a partial rebate paid from its hold, the rest released as a credit', () => {
    expect(statementRow(line({ kind: 'paid', paid_cents: 300, held_cents: 400, released_cents: 100, change_cents: 100 }))).toEqual({
      event: 'Rebate paid', note: '#82 · $3.00 paid from $4.00 held · $1.00 released', change: '+$1.00', tone: 'credit',
    })
  })

  it('shows a full rebate paid from its hold with no change to funds', () => {
    expect(statementRow(line({ kind: 'paid', paid_cents: 400, held_cents: 400, change_cents: 0 }))).toEqual({
      event: 'Rebate paid', note: '#82 · $4.00 paid from $4.00 held', change: '$0.00', tone: 'none',
    })
  })

  it('shows a rebate paid from funds after the hold was released', () => {
    expect(statementRow(line({ kind: 'paid', paid_cents: 300, held_cents: 400, late: true, change_cents: -300 }))).toEqual({
      event: 'Rebate paid', note: '#82 · $3.00 paid from your funds after the deadline', change: '−$3.00', tone: 'debit',
    })
  })

  it("says a rebate is owed until the brand's funds cover it", () => {
    expect(statementRow(line({ kind: 'paid', owed: true, paid_cents: 300, held_cents: 400, released_cents: 100, change_cents: 100 }))).toEqual({
      event: 'Rebate owed',
      note: '#82 · $3.00 due from $4.00 held · $1.00 released · Shopper paid once your funds cover it',
      change: '+$1.00', tone: 'credit',
    })
    expect(statementRow(line({ kind: 'paid', owed: true, late: true, paid_cents: 300, held_cents: 400, change_cents: -300 })).note)
      .toBe('#82 · $3.00 due from your funds after the deadline · Shopper paid once your funds cover it')
  })

  it('shows a released hold as a credit', () => {
    expect(statementRow(line({ kind: 'released', held_cents: 400, released_cents: 400, change_cents: 400 }))).toEqual({
      event: 'Hold released', note: '#82 · No matching receipt by the deadline · $4.00 released', change: '+$4.00', tone: 'credit',
    })
  })

  it('shows a deposit with no reference', () => {
    expect(statementRow(line({ kind: 'deposit', acceptance_id: undefined, change_cents: 10000 }))).toEqual({
      event: 'Deposit', note: '', change: '+$100.00', tone: 'credit',
    })
  })

  it('never writes a missing reference', () => {
    expect(statementRow(line({ kind: 'accepted', acceptance_id: undefined, fee_cents: 150, held_cents: 0, change_cents: -150 })).note)
      .toBe('$1.50 fee · $0.00 held')
  })

  it('reads a server date and refuses a bad one', () => {
    expect(formatWhen('2026-12-12T17:42:00Z')).toMatch(/^Dec 1[23], \d{1,2}:\d{2} [AP]M$/)
    expect(formatWhen('not a date')).toBe('')
  })
})

describe('brand portal billing line', () => {
  it('states the fee, the hold and what is returned', () => {
    expect(billingLine(150, 400)).toBe(
      "You pay $1.50 when a shopper swaps, even if they don't buy. We hold up to $4.00 until the receipt deadline. We pay only verified rebates and return the rest.",
    )
  })
})

describe('brand portal campaign banner', () => {
  const base = { status: 'active', pausedForFunds: false, outOfBudget: false, oneSwapCents: 550 }

  it('says nothing for a live, funded deal', () => {
    expect(campaignBanner(base)).toBeNull()
  })

  it('tells the deal status', () => {
    expect(campaignBanner({ ...base, status: 'paused' })).toEqual({
      tone: 'neutral', title: 'New swaps are paused.', body: 'Shoppers who already swapped still get paid.',
    })
    expect(campaignBanner({ ...base, status: 'pending_review' })?.body).toContain('your funds stay in your account')
    expect(campaignBanner({ ...base, status: 'rejected', reviewNote: 'Claims need proof.' })?.body).toBe(
      'Your funds stay in your account. Our note: Claims need proof.',
    )
  })

  it('says new swaps paused for funds only when the server says so', () => {
    expect(campaignBanner({ ...base, pausedForFunds: true })).toEqual({
      tone: 'warning', title: 'New swaps are paused.',
      body: 'Left to spend is below $5.50, one fee plus one hold. Add funds to restart.',
    })
  })

  it('says a used-up budget, and that Resume alone will not restart the deal', () => {
    expect(campaignBanner({ ...base, status: 'paused', outOfBudget: true })).toEqual({
      tone: 'warning', title: 'New swaps are paused.',
      body: 'This deal has used its budget. Raise the budget below, then resume.',
    })
    expect(campaignBanner({ ...base, outOfBudget: true, pausedForFunds: true })?.body).toBe(
      'This deal has used its budget. Raise the budget below to restart.',
    )
    expect(campaignBanner({ ...base, status: 'pending_review', outOfBudget: true })?.tone).toBe('info')
  })
})

describe('brand portal payment notice', () => {
  const d = { dealId: 7, key: 'k1' }

  it('confirms only what the server confirmed', () => {
    expect(paymentNotice(null)).toBeNull()
    expect(paymentNotice({ ...d, status: 'confirming' })).toEqual({
      tone: 'info', title: 'Confirming your payment.', body: 'Your funds update here once it clears.',
    })
    expect(paymentNotice({ ...d, status: 'slow' })?.body).toBe('This is taking longer than usual. Your funds update here once it clears.')
    expect(paymentNotice({ ...d, status: 'received', amountCents: 10000 })).toEqual({
      tone: 'success', title: 'Payment received.', body: '$100.00 added to your funds.',
    })
  })
})

describe('brand portal results', () => {
  it('waits for shoppers, and for five of them', () => {
    expect(resultFigures({ accepted: 0, proven: 0, paid: 0, cost_per_proven_cents: null })).toEqual({
      waiting: 'Results show here once shoppers accept your swap.',
    })
    expect(resultFigures({ accepted: null, proven: null, paid: null, cost_per_proven_cents: null })).toEqual({
      waiting: 'Results show here once 5 shoppers accept your swap.',
    })
  })

  it('counts proofs apart from payments and words what the server withheld', () => {
    expect(resultFigures({ accepted: 94, proven: 30, paid: 28, cost_per_proven_cents: 642 })).toEqual({
      accepted: '94', proven: '30', provenShare: '(32%)', paid: '28', costPerProven: '$6.42',
    })
    expect(resultFigures({ accepted: 12, proven: null, paid: null, cost_per_proven_cents: null })).toEqual({
      accepted: '12', proven: 'Fewer than 5', provenShare: '', paid: 'Fewer than 5', costPerProven: 'Fewer than 5',
    })
    expect(resultFigures({ accepted: 12, proven: 0, paid: 0, cost_per_proven_cents: null })).toEqual({
      accepted: '12', proven: '0', provenShare: '(0%)', paid: '0', costPerProven: 'None yet',
    })
  })
})

describe('brand portal counts', () => {
  it('writes a withheld count or rate', () => {
    expect(countText(null)).toBe('Fewer than 5')
    expect(countText(0)).toBe('0')
    expect(countText(12)).toBe('12')
    expect(rateText(null)).toBe('Fewer than 5 shoppers')
    expect(rateText(71)).toBe('71%')
  })
})

describe('brand portal deposit attempt', () => {
  const store = () => {
    const m = new Map<string, string>()
    return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) }
  }
  let n = 0
  const key = () => `key-${++n}`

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
    expect(attemptFor(s, '8', 10000, 43, key, 2 + 24 * 3600 * 1000).key).not.toBe(b.key)
  })

  it('forgets a credited attempt, only if it is still the one named', () => {
    const s = store()
    const a = attemptFor(s, '7', 10000, 42, key, 0)
    clearAttempt(s, 'other')
    expect(attemptFor(s, '7', 10000, 42, key, 1).key).toBe(a.key)
    clearAttempt(s, a.key)
    expect(attemptFor(s, '7', 10000, 42, key, 2).key).not.toBe(a.key)
  })

  it('works without storage', () => {
    expect(attemptFor(null, '7', 10000, 42, key, 0).key).toMatch(/^key-/)
    expect(() => clearAttempt(null, 'k')).not.toThrow()
  })
})

describe('brand portal swap preview', () => {
  const deal = {
    offer_brand: "Sir Kensington's", offer_product: 'Classic Mayonnaise', offer_size: '12 oz',
    competitor_product: "Hellmann's", competitor_size: '12 oz', offer_price_cents: 549, competitor_price_cents: 429,
  }

  it("matches the shopper's card", () => {
    const now = new Date('2026-12-12T18:00:00Z')
    expect(swapPreview(deal, 400, '2026-12-19T18:00:00Z', now)).toEqual({
      sponsor: "Sponsored · Sir Kensington's",
      name: "Sir Kensington's Classic Mayonnaise, 12 oz",
      instead: "Instead of Hellmann's, 12 oz, $4.29",
      price: 'Pay $5.49 at the store. Up to $4.00 back after Penny checks your receipt. Add it by Sat, Dec 19.',
      why: "Hellmann's is on your list. Sir Kensington's pays Groflo when you swap. Brands never see your name or your list.",
    })
  })

  it('writes the deadline as the shopper card does', () => {
    const now = new Date('2026-12-12T18:00:00Z')
    expect(formatReceiptBy('2026-12-19T18:00:00Z', now)).toBe('Sat, Dec 19')
    expect(formatReceiptBy('2026-12-13T18:00:00Z', now)).toMatch(/^Sun, Dec 13 at \d{1,2}:\d{2} [AP]M$/)
    expect(formatReceiptBy('', now)).toBe('')
    expect(formatReceiptBy('soon', now)).toBe('')
    expect(swapPreview(deal, 400, 'soon', now).price).toBe('Pay $5.49 at the store. Up to $4.00 back after Penny checks your receipt.')
  })

  it('leaves out what the deal does not say', () => {
    const bare = swapPreview({ offer_brand: 'Acme', offer_product: 'Milk', competitor_product: 'milk' }, 200)
    expect(bare.name).toBe('Acme Milk')
    expect(bare.instead).toBe('Instead of milk')
    expect(bare.price).toBe('Up to $2.00 back after Penny checks your receipt.')
  })
})
