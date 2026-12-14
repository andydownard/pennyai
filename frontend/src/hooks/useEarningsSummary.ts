import { useCallback, useEffect, useRef, useState } from 'react'
import { fetchAPI } from '../api'

export interface EarningsSummary {
  /** Proven money past its hold, not yet paid. null: not loaded (loading or failed). */
  availableCents: number | null
  /** Accepted swaps still waiting for a receipt: the only base of the receipt reminder. */
  needsReceiptCents: number
  /** Every rebate that counts (for "has anything to claim"). */
  totalCents: number
  /** Lines on receipts the shopper sent that wait for their OK, a housemate's swap included. */
  needsOkCount: number
  /** The receipt to open for the first of them (0: none). */
  needsOkReceiptId: number
  /** A receipt the shopper sent is still being read. */
  receiptsReading: boolean
}

/** While a receipt is being read, how often the summary is read again, and at most how many times in a row. */
export const READ_POLL_MS = 4000
export const READ_POLL_MAX = 30

/**
 * The server's money summary (GET /api/earnings), loaded on every signed-in
 * screen change and on demand (after a swap is accepted or a receipt is
 * sent). A failed load sets availableCents to null so the header never shows
 * a false $0.00 (review #3). A receipt is read after its scan answers, so
 * while the server says one is still being read the summary is read again
 * every READ_POLL_MS, and the "needs your OK" prompt shows when the read is
 * done (PR 160 re-check item 8).
 */
export function useEarningsSummary(signedIn: boolean, screen: string) {
  const [summary, setSummary] = useState<EarningsSummary>({ availableCents: null, needsReceiptCents: 0, totalCents: 0, needsOkCount: 0, needsOkReceiptId: 0, receiptsReading: false })
  const readPolls = useRef(0)

  const refresh = useCallback(async () => {
    // fetchAPI resolves null on every failure and never rejects.
    const d = await fetchAPI('/api/earnings') as
      { available_cents?: number; needs_receipt_cents?: number; total_cents?: number; needs_ok_count?: number; needs_ok_receipt_id?: number; receipts_reading?: boolean } | null
    if (!d || typeof d.available_cents !== 'number') {
      setSummary(s => ({ ...s, availableCents: null }))
      return
    }
    setSummary({
      availableCents: d.available_cents,
      needsReceiptCents: typeof d.needs_receipt_cents === 'number' ? d.needs_receipt_cents : 0,
      totalCents: typeof d.total_cents === 'number' ? d.total_cents : 0,
      needsOkCount: typeof d.needs_ok_count === 'number' ? d.needs_ok_count : 0,
      needsOkReceiptId: typeof d.needs_ok_receipt_id === 'number' ? d.needs_ok_receipt_id : 0,
      receiptsReading: d.receipts_reading === true,
    })
  }, [])

  useEffect(() => {
    if (!signedIn || screen === 'login') return
    refresh()
  }, [signedIn, screen, refresh])

  useEffect(() => {
    if (!summary.receiptsReading) {
      readPolls.current = 0
      return
    }
    if (!signedIn || readPolls.current >= READ_POLL_MAX) return
    const timer = setTimeout(() => { readPolls.current++; refresh() }, READ_POLL_MS)
    return () => clearTimeout(timer)
  }, [summary, signedIn, refresh])

  return { ...summary, refresh }
}
