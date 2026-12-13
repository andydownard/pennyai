import { useCallback, useEffect, useState } from 'react'
import { fetchAPI } from '../api'

export interface EarningsSummary {
  /** Proven money past its hold, not yet paid. null: not loaded (loading or failed). */
  availableCents: number | null
  /** Accepted swaps still waiting for a receipt: the only base of the receipt reminder. */
  needsReceiptCents: number
  /** Every rebate that counts (for "has anything to claim"). */
  totalCents: number
  /** Swaps whose receipt is in with a line waiting for the shopper's OK. */
  needsOkCount: number
  /** The receipt to open for the first of them (0: none). */
  needsOkReceiptId: number
}

/**
 * The server's money summary (GET /api/earnings), loaded on every signed-in
 * screen change and on demand (after a swap is accepted). A failed load sets
 * availableCents to null so the header never shows a false $0.00 (review #3).
 */
export function useEarningsSummary(signedIn: boolean, screen: string) {
  const [summary, setSummary] = useState<EarningsSummary>({ availableCents: null, needsReceiptCents: 0, totalCents: 0, needsOkCount: 0, needsOkReceiptId: 0 })

  const refresh = useCallback(async () => {
    // fetchAPI resolves null on every failure and never rejects.
    const d = await fetchAPI('/api/earnings') as
      { available_cents?: number; needs_receipt_cents?: number; total_cents?: number; needs_ok_count?: number; needs_ok_receipt_id?: number } | null
    if (!d || typeof d.available_cents !== 'number') {
      setSummary(s => ({ ...s, availableCents: null }))
      return
    }
    setSummary({
      availableCents: d.available_cents,
      needsReceiptCents: typeof d.needs_receipt_cents === 'number' ? d.needs_receipt_cents : 0,
      totalCents: typeof d.total_cents === 'number' ? d.total_cents : 0,
      // Swaps whose receipt is in with a line waiting for the shopper's OK.
      needsOkCount: typeof d.needs_ok_count === 'number' ? d.needs_ok_count : 0,
      needsOkReceiptId: typeof d.needs_ok_receipt_id === 'number' ? d.needs_ok_receipt_id : 0,
    })
  }, [])

  useEffect(() => {
    if (!signedIn || screen === 'login') return
    refresh()
  }, [signedIn, screen, refresh])

  return { ...summary, refresh }
}
