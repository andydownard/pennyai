import { useState, useRef, useEffect } from 'react'
import { fetchAction } from '../api'
import { track } from '../analytics'
import { trackEvent } from '../ab'
import { haptic } from '../haptics'
import type { ListItem } from '../components/ItemRow'
import { type SwapOffer, rebateCents, formatReceiptBy, formatPrice } from '../components/SwapCard'
import { swapGate } from '../swapGate'

// What Penny says after a swap: the deadline and the most that can come back.
// Nothing is celebrated here; money is celebrated only once it is paid.
// The deadline is the server's, set at accept time (serverBy); the offer's own
// is only a fallback.
function swapAcceptedLine(swap: SwapOffer | undefined, serverBy: string, serverLine: string): string {
  if (!swap) return serverLine || 'Swapped.'
  // fully_free: the server's own line names its reservation window (PANEL-C).
  if (swap.deal_type === 'fully_free' && serverLine) return serverLine
  const head = swap.deal_type === 'trial' ? `Added a free trial of ${swap.offer_brand}.` : `Swapped to ${swap.offer_brand}.`
  const cents = rebateCents(swap)
  if (cents <= 0) return head
  const by = formatReceiptBy(serverBy || swap.receipt_by)
  const how = by ? `Add your receipt by ${by}` : 'Take a photo of your receipt'
  return `${head} ${how} to get up to ${formatPrice(cents)} back.`
}

/** The swap offers without the one on itemId (unchanged when it has none). */
export function withoutSwap(prev: Record<number, SwapOffer>, itemId: number): Record<number, SwapOffer> {
  if (!(itemId in prev)) return prev
  const next = { ...prev }
  delete next[itemId]
  return next
}

export type DisambigItem = {
  item_id: number
  product_category: string
  current_brand: string
  alternatives: string[]
  auto_assigned?: boolean
}

export type SkippedItem = {
  parsed: { name: string; brand: string; quantity: number; size: string; department: string; emoji: string }
  existing_id: number
  reason?: string     // "duplicate" (already on list) or "ambiguous" / "needs_clarification" / "not_a_grocery_item"
  raw_input?: string  // original text that couldn't be parsed
}

interface UseSwapStateOptions {
  setItems: React.Dispatch<React.SetStateAction<ListItem[]>>
  sortItems: (arr: ListItem[]) => ListItem[]
  typePennyHome: (msg: string, btns?: { label: string; onClick: () => void }[]) => void
  showToast: (msg: string, type?: 'success' | 'error') => void
  handleSessionExpired: () => void
  /** After a successful accept: reload the server's claim state (what needs a receipt). */
  onAccepted?: () => void
}

export function useSwapState(options: UseSwapStateOptions) {
  // Keep stable refs for callbacks to avoid stale closures
  const optRef = useRef(options)
  optRef.current = options

  // --- Swap offers by item ---
  const [swapsByItemId, setSwapsByItemId] = useState<Record<number, SwapOffer>>({})

  // --- Review state (recently added/skipped items) ---
  const [lastAdded, setLastAdded] = useState<ListItem[]>([])
  const [lastSkipped, setLastSkipped] = useState<SkippedItem[]>([])
  const [showReviewSheet, setShowReviewSheet] = useState(false)
  const hasReviewedRef = useRef(false)

  // --- Brand disambiguation ---
  const [pennyDisambig, setPennyDisambig] = useState<DisambigItem[]>([])
  const [pennyDisambigIndex, setPennyDisambigIndex] = useState(0)

  const advanceDisambig = () => {
    const next = pennyDisambigIndex + 1
    if (next >= pennyDisambig.length) {
      setPennyDisambig([])
      setPennyDisambigIndex(0)
      optRef.current.typePennyHome("All set! I'll remember those for next time.")
    } else {
      setPennyDisambigIndex(next)
    }
  }

  // Auto-confirm auto-assigned brands after 4s of inactivity
  useEffect(() => {
    if (pennyDisambig.length === 0 || pennyDisambigIndex >= pennyDisambig.length) return
    const d = pennyDisambig[pennyDisambigIndex]
    if (!d?.auto_assigned || !d?.current_brand) return
    const timer = setTimeout(() => {
      handleBrandPick(d.current_brand)
    }, 4000)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pennyDisambigIndex, pennyDisambig])

  const handleBrandPick = async (brand: string) => {
    const d = pennyDisambig[pennyDisambigIndex]
    if (!d) return
    const result = await fetchAction('/api/list/brand-resolve', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ item_id: d.item_id, brand, product_category: d.product_category }),
    })
    if (result.ok) {
      optRef.current.setItems(prev => prev.map(i => i.id === d.item_id ? { ...i, brand } : i))
      setLastAdded(prev => prev.map(i => i.id === d.item_id ? { ...i, brand } : i))
      if (d.auto_assigned) {
        const event = brand === d.current_brand ? 'brand_default_confirmed' : 'brand_default_corrected'
        trackEvent('onboarding_v2', event)
      }
      advanceDisambig()
    } else if (result.status !== 401) {
      optRef.current.showToast('Couldn\'t save brand preference — try again', 'error')
    }
  }

  // Offers whose accept request is on the wire. A ref, not state: two taps in
  // one tick must see the same answer. The server also refuses a second accept.
  const acceptingRef = useRef<Set<number>>(new Set())

  const handleSwapAccept = async (dealId: number, itemId: number) => {
    if (acceptingRef.current.has(itemId)) return
    acceptingRef.current.add(itemId)
    haptic.success()
    const swap = swapsByItemId[itemId]
    // The card stays (spinning, inactive) until the server answers; it is
    // removed on success and simply tappable again on failure.
    try {
      const res = await fetch('/api/list/parse', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        // The shopper's UTC offset (minutes east): a receipt proves the swap
        // only on or after this moment in their local date.
        body: JSON.stringify({
          text: 'accept_swap', swap_deal_id: dealId, swap_item_id: itemId, tz_offset_minutes: 0 - new Date().getTimezoneOffset(), // 0 - x, never -0 (UTC)
        }),
      })
      if (res.status === 401) { optRef.current.handleSessionExpired(); return }
      if (res.ok) {
        const data = await res.json()
        setSwapsByItemId(prev => withoutSwap(prev, itemId))
        const pennyLine: string = typeof data.penny_line === 'string' ? data.penny_line : ''
        const serverBy: string = typeof data.receipt_by === 'string' ? data.receipt_by : ''
        optRef.current.typePennyHome(swapAcceptedLine(swap, serverBy, pennyLine))
        optRef.current.onAccepted?.()
        if (data.updated?.length > 0) {
          optRef.current.setItems(prev => {
            const map = new Map(prev.map(i => [i.id, i]))
            for (const item of data.updated) map.set(item.id, item)
            return optRef.current.sortItems(Array.from(map.values()))
          })
        }
      } else if (res.status === 409) {
        // Already accepted (a double tap, or another device). Say nothing of the server's wording.
        optRef.current.showToast('Something went wrong. Try again.', 'error')
      } else {
        // 400: the server no longer offers this swap (the item changed, the
        // deal ended, the setting is off). Drop the card now.
        if (res.status === 400) setSwapsByItemId(prev => withoutSwap(prev, itemId))
        const err = await res.json().catch(() => null)
        optRef.current.showToast(err?.error || 'Couldn\'t accept the swap', 'error')
      }
    } catch {
      optRef.current.showToast('Connection error — try again', 'error')
    } finally {
      acceptingRef.current.delete(itemId)
    }
  }

  const handleSwapDecline = async (dealId: number, itemId: number) => {
    haptic.double()
    track('swap_declined', { deal_id: dealId })
    setSwapsByItemId(prev => withoutSwap(prev, itemId))
    try {
      await fetch('/api/list/parse', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text: 'decline_swap', swap_deal_id: dealId, swap_item_id: itemId }),
      })
    } catch { /* silent — optimistic removal already done */ }
  }

  // "Turn off sponsored deals" from the Why this? sheet. The server owns the
  // setting; the offers on screen go once it is saved.
  const turnOffSponsored = async () => {
    // Requests already in flight must not bring offers back (review #6).
    swapGate.bump()
    const r = await fetchAction('/api/settings', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ penny_deals: false }),
    })
    if (r.ok) {
      setSwapsByItemId({})
      optRef.current.typePennyHome('Sponsored deals are off.')
    } else if (r.status !== 401) {
      optRef.current.showToast("Couldn't turn off sponsored deals. Try again.", 'error')
    }
  }

  return {
    // Swap offers
    swapsByItemId,
    setSwapsByItemId,
    // Review state
    lastAdded,
    setLastAdded,
    lastSkipped,
    setLastSkipped,
    showReviewSheet,
    setShowReviewSheet,
    hasReviewedRef,
    // Brand disambiguation
    pennyDisambig,
    setPennyDisambig,
    pennyDisambigIndex,
    setPennyDisambigIndex,
    // Handlers
    handleSwapAccept,
    handleSwapDecline,
    turnOffSponsored,
    handleBrandPick,
    advanceDisambig,
  }
}
