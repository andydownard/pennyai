import { useState, useEffect, useCallback } from 'react'
import { createPortal } from 'react-dom'
import { FONT, FONT_XS, FONT_SM, layout, buttons, text } from '../styles'
import { BrandLogo } from './BrandLogo'
import { BottomSheet } from './BottomSheet'
import { trackEvent } from '../ab'
import type { DealType } from '../types'

// Matches the expanded PendingSwap from the backend
export interface SwapOffer {
  deal_id: number
  item_id: number
  offer_brand: string
  offer_product: string
  competitor_product?: string
  discount_cents: number
  offer_price_cents: number
  original_price_cents: number
  offer_size: string
  original_size: string
  offer_unit_price: string
  original_unit_price: string
  /** Above 0 only when the offer's unit price is lower (server-computed). */
  savings_percent: number
  why_bullets: string[] | null
  allergen_warning?: string
  deal_type?: DealType
  quantity_offered?: number
  trial_product_name?: string
  trial_size?: string
  campaign_tag?: string
  ends_at?: string
  max_rebate_cents?: number
  /** When the receipt must be in (RFC 3339). */
  receipt_by?: string
}

interface SwapCardProps {
  swap: SwapOffer
  /** The list item this offer would replace, for "Why this?". */
  itemName?: string
  /** The card spins and stays inactive until this settles (a rejection makes it tappable again). */
  onAccept: (dealId: number, itemId: number) => void | Promise<void>
  onDecline: (dealId: number, itemId: number) => void
  onTurnOffSponsored?: () => void
}

const prefersReducedMotion = () =>
  typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

export function formatPrice(cents: number): string {
  return `$${(cents / 100).toFixed(2)}`
}

/** The most the shopper can get back: the fully free cap, else the deal's rebate. */
export function rebateCents(swap: SwapOffer): number {
  if (swap.deal_type === 'fully_free' && (swap.max_rebate_cents || 0) > 0) return swap.max_rebate_cents || 0
  return swap.discount_cents || 0
}

/**
 * The deadline in the shopper's local time: "Sat, Dec 19", plus the time
 * ("Sat, Dec 19 at 3:00 PM") when it is under two days away, as a 24-hour
 * window is. '' when there is no usable date.
 */
export function formatReceiptBy(iso?: string, now: Date = new Date()): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (isNaN(d.getTime())) return ''
  const day = d.toLocaleDateString('en-US', { weekday: 'short', month: 'short', day: 'numeric' })
  if (d.getTime() - now.getTime() >= 48 * 3600 * 1000) return day
  return `${day} at ${d.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })}`
}

export function SwapCard({ swap, itemName, onAccept, onDecline, onTurnOffSponsored }: SwapCardProps) {
  const [whyOpen, setWhyOpen] = useState(false)
  const [animState, setAnimState] = useState<'idle' | 'accepting' | 'dismissing'>('idle')

  const dealType = swap.deal_type || 'sku_swap'
  const isBogo = dealType === 'bogo'
  const isTrial = dealType === 'trial'
  const brand = swap.offer_brand
  const original = swap.competitor_product || itemName || 'This item'
  const backCents = rebateCents(swap)
  const receiptBy = formatReceiptBy(swap.receipt_by)

  const handleAccept = useCallback((e: React.MouseEvent) => {
    e.stopPropagation()
    if (animState !== 'idle') return
    trackEvent('swap_cta_copy', 'swap_accepted', 1)
    setAnimState('accepting')
  }, [animState])

  const handleDecline = useCallback((e: React.MouseEvent) => {
    e.stopPropagation()
    if (animState !== 'idle') return
    trackEvent('swap_cta_copy', 'swap_declined', 1)
    if (prefersReducedMotion()) {
      onDecline(swap.deal_id, swap.item_id)
      return
    }
    setAnimState('dismissing')
  }, [animState, onDecline, swap.deal_id, swap.item_id])

  // Animation completion — only re-run when animState changes.
  useEffect(() => {
    if (animState === 'accepting') {
      // Stay in 'accepting' (spinner, inactive) until the accept has settled.
      const t = setTimeout(() => {
        Promise.resolve(onAccept(swap.deal_id, swap.item_id))
          .catch(() => {})
          .finally(() => setAnimState('idle'))
      }, prefersReducedMotion() ? 0 : 400)
      return () => clearTimeout(t)
    }
    if (animState === 'dismissing') {
      const t = setTimeout(() => onDecline(swap.deal_id, swap.item_id), 300)
      return () => clearTimeout(t)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [animState])

  const name = isBogo
    ? `${brand} ${swap.offer_product}, ${swap.quantity_offered || 2} for 1`
    : isTrial && swap.trial_product_name
      ? `Free: ${brand} ${swap.trial_product_name}`
      : `${brand} ${swap.offer_product}`
  // A free trial is added beside the shopper's item, never "instead of" it.
  const sizeLine = isTrial ? '' : [swap.offer_size, swap.competitor_product && `instead of ${swap.competitor_product}`].filter(Boolean).join(' · ')
  const actionLabel = isTrial ? 'Add free trial' : 'Swap'
  const actionName = isTrial ? `Add free trial: ${brand} ${swap.trial_product_name || swap.offer_product}` : `Swap to ${brand} ${swap.offer_product}`

  // "Pay $4.49 at the store. Up to $0.80 back after Penny checks your receipt. Add it by Fri, Dec 19."
  const priceLine = [
    swap.offer_price_cents > 0 && `Pay ${formatPrice(swap.offer_price_cents)} at the store.`,
    backCents > 0 && `Up to ${formatPrice(backCents)} back after Penny checks your receipt.`,
    backCents > 0 && receiptBy && `Add it by ${receiptBy}.`,
  ].filter(Boolean).join(' ')

  return (
    <div
      onClick={e => e.stopPropagation()}
      style={{
        margin: '0 0 4px 0',
        borderRadius: '10px',
        border: '1px solid var(--border)',
        backgroundColor: 'var(--surface)',
        overflow: 'hidden',
        transition: animState !== 'idle' ? 'opacity 0.3s ease, max-height 0.3s ease' : undefined,
        opacity: animState === 'dismissing' ? 0 : 1,
        maxHeight: animState === 'dismissing' ? '0px' : '500px',
        ...(animState === 'accepting' ? { backgroundColor: 'color-mix(in srgb, var(--brand) 8%, transparent)' } : {}),
      }}
    >
      <div style={{ padding: '8px 12px 12px 12px' }}>
        {/* Disclosure first: a paid swap always says so (FIX_LIST 13). */}
        <div style={{ ...layout.row, gap: '6px' }}>
          <span style={{ ...text.caption, fontWeight: 600 }}>Sponsored · {brand}</span>
          <button
            type="button"
            onClick={e => { e.stopPropagation(); setWhyOpen(true) }}
            style={{
              ...buttons.reset, minHeight: '44px', margin: '-12px 0 -12px auto',
              color: 'var(--brand)', fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600,
            }}
          >Why this?</button>
        </div>

        <div style={{ display: 'flex', alignItems: 'flex-start', gap: '10px', marginTop: '6px' }}>
          <BrandLogo brand={brand} size={52} />
          <div style={{ ...layout.column, flex: 1, minWidth: 0, gap: '2px' }}>
            <div style={{ ...text.body, fontWeight: 600, lineHeight: 1.3 }}>{name}</div>
            {isTrial && swap.trial_size && (
              <div style={text.caption}>{swap.trial_size}. Keep your original item.</div>
            )}
            {sizeLine && <div style={text.caption}>{sizeLine}</div>}
            {priceLine && (
              <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text)', lineHeight: 1.4 }}>{priceLine}</div>
            )}
            {/* A saving only when the unit price is lower (FIX_LIST 47). */}
            {swap.savings_percent > 0 && (
              <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--brand)', fontWeight: 600 }}>
                {swap.savings_percent}% less per unit.
              </div>
            )}
          </div>
        </div>

        {swap.allergen_warning && (
          <div role="alert" style={{ ...text.caption, fontWeight: 600, color: 'var(--error)', marginTop: '6px' }}>
            {swap.allergen_warning}
          </div>
        )}

        <div style={{ ...layout.rowGap, marginTop: '10px' }}>
          <button
            onClick={handleAccept}
            disabled={animState !== 'idle'}
            aria-busy={animState === 'accepting'}
            aria-label={actionName}
            style={{
              ...layout.columnCenter,
              justifyContent: 'center',
              flex: 1,
              minHeight: '44px',
              backgroundColor: 'var(--brand)',
              color: '#fff',
              border: 'none',
              borderRadius: '10px',
              fontFamily: FONT,
              fontSize: FONT_SM,
              fontWeight: 600,
              cursor: animState === 'idle' ? 'pointer' : 'default',
              opacity: animState === 'idle' ? 1 : 0.7,
              padding: '6px 12px',
            }}
          >
            {animState === 'accepting' ? (
              <span
                data-testid="swap-spinner"
                aria-hidden="true"
                style={{
                  width: '20px', height: '20px', borderRadius: '50%',
                  border: '2.5px solid rgba(255,255,255,0.35)', borderTopColor: '#fff',
                  animation: 'spin 0.8s linear infinite',
                }}
              />
            ) : actionLabel}
          </button>
          <button
            onClick={handleDecline}
            aria-label={`Decline ${isTrial ? 'free trial' : 'swap'} for ${brand} ${swap.offer_product}`}
            style={{
              ...layout.rowCenter,
              flexShrink: 0,
              width: '44px',
              minHeight: '44px',
              backgroundColor: 'transparent',
              color: 'var(--text-secondary)',
              border: '1px solid var(--border)',
              borderRadius: '10px',
              fontFamily: FONT,
              fontSize: '1.125rem',
              cursor: 'pointer',
              padding: 0,
            }}
          >
            ✕
          </button>
        </div>
      </div>

      {typeof document !== 'undefined' && createPortal(
        <BottomSheet open={whyOpen} onClose={() => setWhyOpen(false)} title="Why this?">
          <p style={{ ...text.body, margin: '0 0 8px' }}>{original} is on your list. {brand} pays Groflo when you {isTrial ? 'add the free trial' : 'swap'}.</p>
          <p style={{ ...text.body, color: 'var(--text-secondary)', margin: '0 0 16px' }}>Brands never see your name or your list.</p>
          {/* The brand's own points, kept apart from Penny's reasons and labeled as the brand's. */}
          {swap.why_bullets && swap.why_bullets.length > 0 && (
            <div style={{ margin: '0 0 16px' }}>
              <div style={{ ...text.caption, fontWeight: 600, marginBottom: '4px' }}>From {brand}</div>
              <ul style={{ margin: 0, paddingLeft: '18px' }}>
                {swap.why_bullets.map((b, i) => <li key={i} style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text)', lineHeight: 1.5 }}>{b}</li>)}
              </ul>
            </div>
          )}
          <button
            type="button"
            onClick={() => setWhyOpen(false)}
            style={{
              width: '100%', minHeight: '44px', border: 'none', borderRadius: '12px',
              backgroundColor: 'var(--brand)', color: '#fff', fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, cursor: 'pointer',
            }}
          >Got it</button>
          {onTurnOffSponsored && (
            <button
              type="button"
              onClick={() => { setWhyOpen(false); onTurnOffSponsored() }}
              style={{
                ...buttons.reset, display: 'block', width: '100%', minHeight: '44px', marginTop: '4px',
                color: 'var(--brand)', fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600,
              }}
            >Turn off sponsored deals</button>
          )}
        </BottomSheet>,
        document.body,
      )}
    </div>
  )
}
