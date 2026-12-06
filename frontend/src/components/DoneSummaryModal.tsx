import { useEffect, useRef, useState } from 'react'
import { fetchAPI } from '../api'
import { FONT, FONT_XS, FONT_BASE, FONT_XL, layout, buttons, text } from '../styles'
import type { ListItem } from './ItemRow'

const SAVE_FAILED = "I couldn't save your trip. Try again?"

type SavedItem = Pick<ListItem, 'name' | 'brand' | 'department' | 'quantity' | 'size' | 'notes'>

/**
 * Add the trip's checked items to the household's "My Groceries" saved list, making the list when
 * there is none. True once they are saved; false when any request failed (fetchAPI answers null),
 * so the caller never cancels the trip or clears the list on top of a save that did not happen.
 * A read that failed is a failure, not "no list yet": guessing would make a second My Groceries.
 */
async function saveToMasterList(checkedItems: SavedItem[]): Promise<boolean> {
  const lists = await fetchAPI('/api/saved-lists') as Array<{ id: number; name: string }> | null
  if (!Array.isArray(lists)) return false
  const master = lists.find(l => l.name === 'My Groceries')
  // Merge into the existing master list (it skips duplicates), or create the list with these items.
  const saved = await fetchAPI(master ? `/api/saved-lists/${master.id}/merge` : '/api/saved-lists', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(master ? { items: checkedItems } : { name: 'My Groceries', items: checkedItems }),
  })
  return saved !== null
}

interface DoneSummaryData {
  checkedCount: number
  totalCount: number
  tripStartedAt: string | null
}

interface DoneSummaryModalProps {
  data: DoneSummaryData
  isFirstTrip: boolean
  items: ListItem[]
  typePennyHome: (msg: string) => void
  showToast: (message: string, type?: 'success' | 'error') => void
  handleCancelTrip: () => Promise<void>
  handleClearList: (all?: boolean, ids?: number[]) => Promise<void>
  onClose: () => void
  onFinish: (isFirstTrip: boolean) => void
  onSnapReceipt: () => void
  hasSwapsToClaim?: boolean
}

export function DoneSummaryModal({
  data, isFirstTrip, items, typePennyHome, showToast,
  handleCancelTrip, handleClearList, onClose, onFinish, onSnapReceipt,
  hasSwapsToClaim,
}: DoneSummaryModalProps) {
  // Focus-restore: capture trigger element on mount, restore on unmount
  const triggerRef = useRef<Element | null>(null)
  useEffect(() => {
    triggerRef.current = document.activeElement
    return () => {
      if (triggerRef.current && triggerRef.current instanceof HTMLElement) {
        triggerRef.current.focus()
      }
    }
  }, [])

  // One run per tap. The ref stops a second tap in the same tick, before the button has drawn disabled.
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  const [saveFailed, setSaveFailed] = useState(false)
  // False once the summary is gone (Keep shopping, or the back gesture): a save still running must
  // not go on to cancel the trip and clear the list the person chose to keep shopping with.
  const aliveRef = useRef(true)
  useEffect(() => {
    aliveRef.current = true
    return () => { aliveRef.current = false }
  }, [])

  const finish = async () => {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setSaveFailed(false)
    // The checked items as the shopper sees them now. These are saved, and only these are cleared:
    // an item a housemate checks off while the save runs stays on the list.
    const shownChecked = items.filter(i => i.checked)
    try {
      // Auto-merge checked items into the "My Groceries" master list
      if (data.checkedCount > 0) {
        const checkedItems = shownChecked.map(i => ({
          name: i.name, brand: i.brand, department: i.department,
          quantity: i.quantity, size: i.size, notes: i.notes,
        }))
        const saved = await saveToMasterList(checkedItems)
        if (!aliveRef.current) return
        if (!saved) {
          // The trip and the list stay as they were, and the button can be tapped again.
          setSaveFailed(true)
          showToast(SAVE_FAILED, 'error')
          return
        }
        typePennyHome('Updated your master grocery list — ask me to load it anytime!')
      }
      await handleCancelTrip()
      if (data.checkedCount > 0) {
        await handleClearList(false, shownChecked.map(i => i.id))
      }
      onFinish(isFirstTrip)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  const tripDuration = (() => {
    if (!data.tripStartedAt) return null
    const startTime = new Date(data.tripStartedAt)
    const mins = Math.round((Date.now() - startTime.getTime()) / 60000)
    if (mins < 1 || mins > 480) return null
    const hrs = Math.floor(mins / 60)
    const remMins = mins % 60
    const durationText = hrs > 0 ? `${hrs}h ${remMins}m` : `${mins} min${mins !== 1 ? 's' : ''}`
    return data.checkedCount >= data.totalCount
      ? `Everything in ${durationText}!`
      : `${durationText} in the store`
  })()

  return (
    <div role="presentation" style={{
      position: 'fixed', inset: 0, zIndex: 9999,
      display: 'flex', flexDirection: 'column' as const, alignItems: 'center', justifyContent: 'center',
      backgroundColor: 'rgba(0,0,0,0.6)',
      padding: '24px',
    }}>
      <div role="dialog" aria-modal="true" aria-label="Trip summary" style={{
        backgroundColor: 'var(--surface)', borderRadius: '20px', padding: '32px 24px',
        maxWidth: '360px', width: '100%', textAlign: 'center' as const,
      }}>
        <div style={{ fontSize: '48px', marginBottom: '12px' }}>
          {isFirstTrip ? '🎉' : '✓'}
        </div>
        <div style={{ fontFamily: FONT, fontSize: FONT_XL, fontWeight: 700, color: 'var(--text)', marginBottom: '4px' }}>
          {isFirstTrip ? 'First trip complete!' : 'Nice work!'}
        </div>
        <div style={{ ...text.body, color: 'var(--text-secondary)', marginBottom: '4px' }}>
          {data.checkedCount} of {data.totalCount} item{data.totalCount !== 1 ? 's' : ''} checked off
        </div>

        {tripDuration ? (
          <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)', marginBottom: '16px' }}>
            {tripDuration}
          </div>
        ) : (
          <div style={{ marginBottom: '16px' }} />
        )}

        {/* The toast is drawn under this dialog's backdrop, so a failed save is also said here. */}
        {saveFailed && (
          <div role="alert" style={{ ...text.error, marginBottom: '12px' }}>{SAVE_FAILED}</div>
        )}

        {/* Clear checked items — auto-merges checked items into master list */}
        <button
          onClick={finish}
          disabled={busy}
          style={{
            ...buttons.primary,
            padding: '14px', borderRadius: '10px', fontSize: FONT_BASE,
            marginBottom: '8px',
            opacity: busy ? 0.5 : 1,
          }}
        >
          {data.checkedCount > 0 ? 'Clear checked & finish' : 'Finish trip'}
        </button>

        <button
          onClick={onClose}
          style={{
            ...buttons.reset, ...text.secondary,
            width: '100%', padding: '10px',
          }}
        >
          Keep shopping
        </button>

        {/* Receipt scan button — only show when user has accepted swaps to verify */}
        {hasSwapsToClaim && <button
          onClick={onSnapReceipt}
          style={{
            ...layout.rowCenter, ...text.body,
            width: '100%', marginTop: '16px', padding: '12px', borderRadius: '10px', gap: '8px',
            border: '1px solid var(--brand)', backgroundColor: 'color-mix(in srgb, var(--brand) 3%, transparent)',
            fontWeight: 600, color: 'var(--brand)', cursor: 'pointer',
          }}
        >
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"/>
            <circle cx="12" cy="13" r="4"/>
          </svg>
          Snap your receipt
        </button>}
      </div>
    </div>
  )
}
