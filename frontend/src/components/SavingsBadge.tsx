import { FONT, FONT_LG, layout } from '../styles'

/**
 * Home header amount: the available balance only (proven money past its hold,
 * not yet paid; `available_cents` from GET /api/earnings). It never shows
 * offers on screen or swaps just accepted, so its meaning never changes and
 * nothing is counted before proof (FIX_LIST 46).
 */
export function SavingsBadge({ availableCents, onOpen }: {
  /** null: the balance not loaded. Shown as such, never as $0.00. */
  availableCents: number | null
  onOpen: () => void
}) {
  const amount = availableCents === null ? 'Savings' : `$${(availableCents / 100).toFixed(2)}`
  return (
    <button
      type="button"
      onClick={onOpen}
      aria-label={availableCents === null ? 'View savings, balance not loaded' : `View savings, ${amount} available`}
      style={{
        ...layout.column,
        marginLeft: 'auto',
        alignItems: 'center',
        justifyContent: 'center',
        minWidth: '56px',
        minHeight: '44px',
        lineHeight: 1.1,
        background: 'var(--brand-tint)',
        border: 'none',
        borderRadius: '12px',
        padding: '6px 12px',
        cursor: 'pointer',
        fontFamily: FONT,
      }}
    >
      <b style={{ fontSize: FONT_LG, fontWeight: 600, color: 'var(--brand)', fontVariantNumeric: 'tabular-nums' }}>
        {amount}
      </b>
    </button>
  )
}
