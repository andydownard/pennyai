import { useState, useRef, useCallback, useEffect, memo } from 'react'
import { BrandLogo } from './BrandLogo'
import { MoneyChip } from './MoneyChip'
import { StatusBadge } from './StatusBadge'
import { SwapCard, type SwapOffer } from './SwapCard'
import { FONT, FONT_2XS, FONT_XS, FONT_BASE, layout, buttons, text } from '../styles'
import { haptic } from '../haptics'

export type ListItem = {
  id: number
  name: string
  brand: string
  department: string
  quantity: number
  size: string
  notes: string
  source: string
  checked: boolean
  urgent: boolean
  created_at: string
  added_by_name: string
  claimed_by_id: string | null
  claimed_by_name: string
  swap_savings_cents: number
  emoji: string
  // Who checked the item off (null when unchecked or unknown). Not shown yet.
  checked_by_id?: string | null
  checked_by_name?: string | null
  // The row's version on the server; it changes whenever the row changes.
  // A swipe delete sends it back so a housemate's change is never erased.
  version?: string
  // Counts changes to checked; the offline queue sends it back as "version" (Build requirement 7).
  check_version?: number
  // On a check-off answer: the check version that op committed at (a replay may show a newer one).
  op_version?: number
  // The brand of the paid swap accepted for this item, '' when none ("Sponsored · Brand").
  sponsored_brand?: string
}

interface ItemRowProps {
  item: ListItem
  isNew: boolean
  currentUserId: string | null
  swap?: SwapOffer
  onToggle: (id: number) => void
  onTap: (item: ListItem) => void
  onDelete: (id: number) => void
  onLongPress: (id: number) => void
  onSwapAccept: (dealId: number, itemId: number) => void | Promise<void>
  onSwapDecline: (dealId: number, itemId: number) => void
  onTurnOffSponsored?: () => void
}

function relativeTimestamp(createdAt: string): string | null {
  const created = new Date(createdAt)
  if (isNaN(created.getTime())) return null
  const diffMs = Date.now() - created.getTime()
  if (diffMs < 0 || diffMs >= 3600000) return null
  const diffSec = Math.floor(diffMs / 1000)
  if (diffSec < 60) return 'just now'
  const diffMin = Math.floor(diffSec / 60)
  return `${diffMin} min ago`
}

// Who is getting an item. Own claim by id (never by name: the optimistic claim
// carries no name, and a housemate may be called "Me"). A housemate shows by
// first name, cut to 12 characters; no name shows "Claimed".
function claimInfo(item: ListItem, currentUserId: string | null): { badge: string; spoken: string; own: boolean } | null {
  if (!item.claimed_by_id || item.checked) return null
  if (currentUserId !== null && item.claimed_by_id === currentUserId) return { badge: 'You', spoken: "you're getting this", own: true }
  const first = (item.claimed_by_name || '').trim().split(/\s+/)[0] || ''
  if (!first) return { badge: 'Claimed', spoken: 'someone is getting this', own: false }
  const chars = Array.from(first)
  return { badge: chars.length > 12 ? chars.slice(0, 12).join('') + '…' : first, spoken: `${first} is getting this`, own: false }
}

const styles = {
  row: {
    ...layout.row,
    borderBottom: '1px solid var(--border)',
    backgroundColor: 'var(--surface)',
  } as React.CSSProperties,

  checkBtn: {
    ...buttons.reset,
    ...layout.row,
    padding: '12px 8px 12px 14px',
    flexShrink: 0,
    minWidth: '44px',
    minHeight: '44px',
  } as React.CSSProperties,

  check: (checked: boolean): React.CSSProperties => ({
    ...layout.rowCenter,
    width: '20px',
    height: '20px',
    borderRadius: '50%',
    border: `2px solid ${checked ? 'var(--brand)' : 'var(--checkbox-border, var(--text-secondary))'}`,
    backgroundColor: checked ? 'var(--brand)' : 'transparent',
    flexShrink: 0,
    fontSize: FONT_2XS,
    fontWeight: 700,
    color: '#fff',
    transition: 'all 0.2s ease',
  }),

  center: {
    ...layout.column,
    flex: 1,
    padding: '7px 0',
    cursor: 'pointer',
    gap: '1px',
  } as React.CSSProperties,

  name: (checked: boolean): React.CSSProperties => ({
    fontFamily: FONT,
    fontSize: FONT_BASE,
    color: checked ? 'var(--text-secondary)' : 'var(--text)',
    textDecoration: checked ? 'line-through' : 'none',
    transition: 'all 0.15s',
  }),

  meta: text.caption as React.CSSProperties,
}

const DELETE_THRESHOLD = 80
const CHECK_THRESHOLD = 60
const REDUCED_MOTION = typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
// How long the check-off confirmation shows. iPhone ignores navigator.vibrate, so the
// haptic alone confirms nothing there (FIX_LIST row 52).
const CHECK_FLASH_MS = 700

if (typeof document !== 'undefined' && !document.getElementById('groflo-check-pop-css')) {
  const style = document.createElement('style')
  style.id = 'groflo-check-pop-css'
  style.textContent = `@keyframes grofloCheckPop { 0% { transform: scale(1); } 40% { transform: scale(1.35); } 100% { transform: scale(1); } }`
  document.head.appendChild(style)
}

function ItemRowBase({ item, isNew, currentUserId, swap, onToggle, onTap, onDelete, onLongPress, onSwapAccept, onSwapDecline, onTurnOffSponsored }: ItemRowProps) {
  const claim = claimInfo(item, currentUserId)
  const ts = relativeTimestamp(item.created_at)
  const [swipeX, setSwipeX] = useState(0)
  // Closed at first: "Sponsored · Brand" shows before the card (FIX_LIST 13).
  const [swapOpen, setSwapOpen] = useState(false)
  const touchRef = useRef<{ startX: number; startY: number; swiping: boolean } | null>(null)
  const longPressTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const longPressFired = useRef(false)
  // Tracks whether the current swipe has already buzzed for each commit
  // threshold, so we fire one pulse on crossing (and again if the user
  // backs off and re-crosses) rather than on every touchmove frame.
  const crossed = useRef({ check: false, delete: false })

  // A visible check-off confirmation: the circle pops and the row flashes green once,
  // whenever the item turns checked (not on first render, not on uncheck).
  const [justChecked, setJustChecked] = useState(false)
  const wasChecked = useRef(item.checked)
  useEffect(() => {
    const turnedOn = item.checked && !wasChecked.current
    wasChecked.current = item.checked
    if (!turnedOn) { setJustChecked(false); return }
    setJustChecked(true)
    const t = setTimeout(() => setJustChecked(false), CHECK_FLASH_MS)
    return () => clearTimeout(t)
  }, [item.checked])

  const onTouchStart = useCallback((e: React.TouchEvent) => {
    const t = e.touches[0]
    touchRef.current = { startX: t.clientX, startY: t.clientY, swiping: false }
    crossed.current = { check: false, delete: false }
    longPressFired.current = false
    longPressTimer.current = setTimeout(() => {
      longPressFired.current = true
      touchRef.current = null // prevent swipe after long-press
      onLongPress(item.id)
    }, 500)
  }, [onLongPress, item.id])

  const onTouchMove = useCallback((e: React.TouchEvent) => {
    if (!touchRef.current) return
    const t = e.touches[0]
    const dx = t.clientX - touchRef.current.startX
    const dy = t.clientY - touchRef.current.startY

    // Cancel long-press on any movement
    if (Math.abs(dx) > 5 || Math.abs(dy) > 5) {
      if (longPressTimer.current) { clearTimeout(longPressTimer.current); longPressTimer.current = null }
    }

    // Decide direction on first significant move
    if (!touchRef.current.swiping && Math.abs(dx) < 10 && Math.abs(dy) < 10) return
    if (!touchRef.current.swiping) {
      if (Math.abs(dy) > Math.abs(dx)) { touchRef.current = null; return } // vertical scroll
      touchRef.current.swiping = true
    }

    // Allow left swipe (delete) and right swipe (check/uncheck)
    const clamped = Math.max(Math.min(dx, CHECK_THRESHOLD * 1.3), -DELETE_THRESHOLD * 1.3)

    // Fire one haptic pulse the frame the swipe crosses each commit threshold,
    // so the user can feel when the action will trigger. Reset on backing off
    // so a re-cross buzzes again.
    if (clamped >= CHECK_THRESHOLD) {
      if (!crossed.current.check) { haptic.tap(); crossed.current.check = true }
    } else { crossed.current.check = false }
    if (clamped <= -DELETE_THRESHOLD) {
      if (!crossed.current.delete) { haptic.medium(); crossed.current.delete = true }
    } else { crossed.current.delete = false }

    setSwipeX(clamped)
  }, [])

  const onTouchEnd = useCallback(() => {
    if (longPressTimer.current) { clearTimeout(longPressTimer.current); longPressTimer.current = null }
    if (longPressFired.current) { longPressFired.current = false; return }
    if (!touchRef.current?.swiping) { touchRef.current = null; return }
    touchRef.current = null
    if (swipeX <= -DELETE_THRESHOLD) {
      haptic.heavy()
      onDelete(item.id)
    } else if (swipeX >= CHECK_THRESHOLD) {
      onToggle(item.id)
    }
    setSwipeX(0)
  }, [swipeX, onDelete, onToggle, item.id])

  const isDeleteRevealed = swipeX < -10
  const isCheckRevealed = swipeX > 10
  const deleteOpacity = Math.min(1, Math.abs(swipeX) / DELETE_THRESHOLD)
  const checkOpacity = Math.min(1, swipeX / CHECK_THRESHOLD)

  return (
    <div style={{ position: 'relative', overflow: 'hidden' }}>
      {/* Check/uncheck action behind the row (right swipe) */}
      {isCheckRevealed && (
        <div
          style={{
            ...layout.rowCenter,
            position: 'absolute', left: 0, top: 0, bottom: 0,
            width: `${swipeX}px`,
            backgroundColor: 'var(--success, #22c55e)',
            color: '#fff', fontFamily: FONT, fontSize: FONT_XS, fontWeight: 600,
            opacity: checkOpacity,
            gap: '4px',
          }}
          aria-hidden="true"
        >
          {swipeX > 30 && (
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="#fff" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="20 6 9 17 4 12"/>
            </svg>
          )}
        </div>
      )}
      {/* Delete action behind the row (left swipe) */}
      {isDeleteRevealed && (
        <div
          style={{
            ...layout.rowCenter,
            position: 'absolute', right: 0, top: 0, bottom: 0,
            width: `${Math.abs(swipeX)}px`,
            backgroundColor: 'var(--error)',
            color: '#fff', fontFamily: FONT, fontSize: FONT_XS, fontWeight: 600,
            opacity: deleteOpacity,
          }}
          aria-hidden="true"
        >
          {Math.abs(swipeX) > 40 && (
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="#fff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="3 6 5 6 21 6"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/>
            </svg>
          )}
        </div>
      )}
      <div
        onTouchStart={onTouchStart}
        onTouchMove={onTouchMove}
        onTouchEnd={onTouchEnd}
        style={{
          ...styles.row,
          position: 'relative' as const,
          transform: swipeX !== 0 ? `translateX(${swipeX}px)` : undefined,
          transition: !touchRef.current?.swiping && !REDUCED_MOTION ? 'transform 0.2s ease' : undefined,
          ...(item.checked ? { backgroundColor: 'var(--bg)', opacity: 0.7 } : {}),
          ...(isNew ? {
            backgroundColor: 'color-mix(in srgb, var(--brand) 8%, transparent)',
            transition: 'background-color 1.5s ease',
          } : {}),
          ...(!item.checked && item.urgent ? { backgroundColor: 'var(--error-bg)' } : {}),
          ...(justChecked ? { backgroundColor: 'var(--success-bg)', opacity: 1 } : {}),
        }}>
        <button onClick={() => onToggle(item.id)} style={styles.checkBtn} aria-label={`${item.checked ? 'Uncheck' : 'Check off'} ${item.brand && !item.name.toLowerCase().includes(item.brand.toLowerCase()) ? item.brand + ' ' : ''}${item.name}`}>
          <span
            data-just-checked={justChecked || undefined}
            style={{
              ...styles.check(item.checked),
              ...(justChecked ? {
                boxShadow: '0 0 0 4px color-mix(in srgb, var(--brand) 25%, transparent)',
                animation: REDUCED_MOTION ? undefined : `grofloCheckPop ${CHECK_FLASH_MS / 2}ms ease-out`,
              } : {}),
            }}
            aria-hidden="true"
          >
            {item.checked && <svg width="12" height="12" viewBox="0 0 12 12" fill="none"><path d="M2.5 6L5 8.5L9.5 3.5" stroke="#fff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"/></svg>}
          </span>
        </button>
        <div style={{ marginRight: '8px' }}>
          <BrandLogo brand={item.brand} size={36} opacity={item.checked ? 0.4 : 1} itemName={item.name} department={item.department} emoji={item.emoji} />
        </div>
        <div style={styles.center} onClick={() => onTap(item)} role="button" tabIndex={0} aria-label={`Edit ${item.brand && !item.name.toLowerCase().includes(item.brand.toLowerCase()) ? item.brand + ' ' : ''}${item.name}${claim ? `, ${claim.spoken}` : ''}`} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onTap(item) } }}>
          <span style={styles.name(item.checked)}>
            {item.brand && !item.name.toLowerCase().includes(item.brand.toLowerCase()) ? `${item.brand} ` : ''}{item.name}
          </span>
          {(item.quantity > 1 || item.size || item.notes) && (
            <span style={styles.meta}>
              {item.quantity > 1 ? `×${item.quantity}` : ''}{item.quantity > 1 && item.size ? ' · ' : ''}{item.size}{(item.quantity > 1 || item.size) && item.notes ? ' · ' : ''}{item.notes}
            </span>
          )}
          {ts && (
            <span style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)' }}>
              {ts}
            </span>
          )}
        </div>
        {(item.urgent || claim || item.swap_savings_cents > 0 || (swap && !item.checked)) && (
          <div style={{ ...layout.column, gap: '4px', alignItems: 'flex-end', flexShrink: 0, paddingRight: '12px' }}>
            {item.swap_savings_cents > 0 ? (
              <MoneyChip kind="taken" cents={item.swap_savings_cents} />
            ) : swap && !item.checked ? (
              <MoneyChip kind="offer" brand={swap.offer_brand} expanded={swapOpen} onToggle={() => setSwapOpen(o => !o)} />
            ) : null}
            {item.urgent && (
              <StatusBadge label="🔥 Urgent" variant="error" bordered />
            )}
            {claim && (
              <span data-claim-badge aria-hidden="true" style={{
                fontSize: FONT_2XS, fontWeight: 600, borderRadius: '10px', padding: '2px 8px',
                whiteSpace: 'nowrap',
                ...(claim.own
                  ? { backgroundColor: 'var(--success-bg)', color: 'var(--success)', border: '1px solid color-mix(in srgb, var(--success) 25%, transparent)' }
                  : { backgroundColor: 'var(--bg)', color: 'var(--text)', border: '1px solid var(--border)' }),
              }}>
                {claim.badge}
              </span>
            )}
          </div>
        )}
      </div>
      {swap && !item.checked && swapOpen && (
        <div style={{ padding: '0 8px 4px 8px' }}>
          <SwapCard
            swap={swap}
            itemName={item.name}
            onAccept={onSwapAccept}
            onDecline={onSwapDecline}
            onTurnOffSponsored={onTurnOffSponsored}
          />
        </div>
      )}
    </div>
  )
}

// Memoized so a list of many rows doesn't all re-render on every parent update
// (e.g. Penny's typewriter ticking). Effective when the handler props are
// stable; harmless otherwise.
export const ItemRow = memo(ItemRowBase)
