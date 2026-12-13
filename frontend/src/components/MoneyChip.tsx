import { FONT } from '../styles'

/**
 * Row chip from the Groflo money display design (board 1).
 * "taken": a swap already made, "Up to $X back" (filled, with a check): the money
 * comes only after the receipt proves the buy (FIX_LIST 46).
 * "offer": a sponsored swap still on offer, "Sponsored · Brand" (outlined), shown
 * before any tap (FIX_LIST 13). Tapping it opens the swap card.
 */
export function MoneyChip({ cents = 0, brand = '', kind, expanded, onToggle }: { cents?: number; brand?: string; kind: 'taken' | 'offer'; expanded?: boolean; onToggle?: () => void }) {
  const taken = kind === 'taken'
  const Tag = onToggle ? 'button' : 'span'
  return (
    <Tag
      {...(onToggle ? { type: 'button' as const, onClick: onToggle, 'aria-expanded': !!expanded, 'aria-label': `Show the sponsored swap from ${brand}` } : {})}
      style={{ cursor: onToggle ? 'pointer' : undefined, minHeight: onToggle ? '32px' : undefined,
        display: 'inline-flex', alignItems: 'center', gap: '4px',
        padding: taken ? '4px 12px' : '3px 12px', borderRadius: '999px',
        fontFamily: FONT, fontSize: '0.875rem', fontWeight: 600,
        fontVariantNumeric: 'tabular-nums', whiteSpace: 'nowrap',
        background: taken ? 'var(--brand-tint, color-mix(in srgb, var(--brand) 8%, transparent))' : 'var(--surface)',
        color: 'var(--brand)',
        border: taken ? 'none' : '1.5px solid var(--brand)',
      }}
    >
      {taken && (
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12" /></svg>
      )}
      {taken ? `Up to $${(cents / 100).toFixed(2)} back` : `Sponsored · ${brand}`}
    </Tag>
  )
}
