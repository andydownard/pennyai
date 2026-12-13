import { useState, useEffect, useRef } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { fetchAPI } from '../api'
import { FONT, FONT_2XS, FONT_XS, FONT_SM, FONT_BASE, FONT_MD, layout, text } from '../styles'
import { type ReceiptSummary, type ReceiptLineItem } from '../types'

interface ReceiptScreenProps {
  onSnapReceipt: () => void
  /** A receipt to open on arrival (Home's "needs your OK" link). */
  openReceiptId?: number
  /** Called once that link has been used, so a later visit opens the list. */
  onOpenReceiptUsed?: () => void
  hasAcceptedSwaps?: boolean
}

export function ReceiptScreen({ onSnapReceipt, hasAcceptedSwaps = true, openReceiptId, onOpenReceiptUsed }: ReceiptScreenProps) {
  const [receipts, setReceipts] = useState<ReceiptSummary[]>([])
  const [loading, setLoading] = useState(true)
  const [selectedReceipt, setSelectedReceipt] = useState<ReceiptSummary | null>(null)
  const [lineItems, setLineItems] = useState<ReceiptLineItem[]>([])
  const [lineItemsLoading, setLineItemsLoading] = useState(false)
  // What she has answered about Penny's unsure matches, by line id. A line she has not
  // answered is absent: nothing is decided for her.
  const [confirmingItems, setConfirmingItems] = useState<Record<number, boolean>>({})
  const [submitting, setSubmitting] = useState(false)
  const [saveFailed, setSaveFailed] = useState(false)
  const submittingRef = useRef(false)
  const loadedRef = useRef(false)

  // Lines Penny matched with a name but is not sure about. The server decides what is
  // unsure; the screen only asks about the lines of the receipt that is open.
  const lowConfidenceItems = lineItems.filter(li => li.confidence === 'low' && li.matched_name)
  const hasUnconfirmed = lowConfidenceItems.length > 0
  // Saving needs at least one of those lines answered.
  const answeredCount = lowConfidenceItems.filter(li => confirmingItems[li.id] !== undefined).length
  const saveDisabled = submitting || answeredCount === 0

  useEffect(() => {
    if (loadedRef.current) return
    loadedRef.current = true
    loadReceipts()
  }, [])

  const loadReceipts = async () => {
    setLoading(true)
    const result = await fetchAPI('/api/receipts')
    if (Array.isArray(result)) {
      setReceipts(result as ReceiptSummary[])
      const wanted = openReceiptId ? (result as ReceiptSummary[]).find(r => r.id === openReceiptId) : undefined
      if (wanted) openReceipt(wanted)
    }
    if (openReceiptId) onOpenReceiptUsed?.()
    setLoading(false)
  }

  const openReceipt = async (receipt: ReceiptSummary) => {
    setSelectedReceipt(receipt)
    // Nothing is decided on open, and answers from another receipt never carry over,
    // even if these lines fail to load below.
    setConfirmingItems({})
    setSaveFailed(false)
    setLineItemsLoading(true)
    const result = await fetchAPI(`/api/receipts/${receipt.id}/items`)
    if (Array.isArray(result)) {
      setLineItems(result as ReceiptLineItem[])
    }
    setLineItemsLoading(false)
  }

  const handleConfirmSubmit = async () => {
    if (!selectedReceipt || submittingRef.current) return

    // Only the unsure lines of this receipt that she answered, in receipt order.
    const confirmations = lowConfidenceItems
      .filter(li => confirmingItems[li.id] !== undefined)
      .map(li => ({
        line_item_id: li.id,
        confirmed: confirmingItems[li.id],
        matched_name: li.matched_name || '',
      }))
    if (confirmations.length === 0) return

    // A ref as well as the disabled button: two clicks in one tick land before React re-renders.
    submittingRef.current = true
    setSubmitting(true)
    setSaveFailed(false)
    try {
      let saved = false
      try {
        const result = await fetchAPI(`/api/receipts/${selectedReceipt.id}/confirm`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ confirmations }),
        })
        saved = result !== null
      } catch {
        saved = false
      }
      // Reload only after a save; a failed one leaves her answers where they are, and says so.
      if (saved) await openReceipt(selectedReceipt)
      else setSaveFailed(true)
    } finally {
      submittingRef.current = false
      setSubmitting(false)
    }
  }

  const formatDate = (dateStr: string) => {
    if (!dateStr) return ''
    const d = new Date(dateStr.includes('T') ? dateStr : dateStr + 'T00:00:00')
    return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' })
  }

  const formatPrice = (cents: number) => {
    return `$${(cents / 100).toFixed(2)}`
  }

  // Receipt detail view
  if (selectedReceipt) {
    return (
      <div style={{ padding: '0 16px 20px' }}>
        {/* Back button */}
        <button
          onClick={() => { setSelectedReceipt(null); setLineItems([]); setConfirmingItems({}); setSaveFailed(false) }}
          style={{
            background: 'none', border: 'none', padding: '12px 0', cursor: 'pointer',
            fontFamily: FONT, fontSize: FONT_SM, color: 'var(--brand)', fontWeight: 500,
            display: 'flex', alignItems: 'center', gap: '4px',
          }}
        >
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <polyline points="15 18 9 12 15 6"/>
          </svg>
          Receipts
        </button>

        {/* Receipt header */}
        <div style={{
          backgroundColor: 'var(--surface)', borderRadius: '10px', padding: '16px',
          border: '1px solid var(--border)', marginBottom: '12px',
        }}>
          <div style={{ fontFamily: FONT, fontSize: FONT_MD, fontWeight: 600, color: 'var(--text)' }}>
            {selectedReceipt.store_name || 'Receipt'}
          </div>
          <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)', marginTop: '4px' }}>
            {formatDate(selectedReceipt.transaction_date || selectedReceipt.created_at)}
          </div>
          <div style={{ display: 'flex', gap: '16px', marginTop: '10px' }}>
            <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)' }}>
              {selectedReceipt.items_found} items found
            </div>
            <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)' }}>
              {selectedReceipt.items_matched} matched
            </div>
            {selectedReceipt.total_cents > 0 && (
              <div style={{ fontFamily: FONT, fontSize: FONT_XS, fontWeight: 600, color: 'var(--text)' }}>
                {formatPrice(selectedReceipt.total_cents)}
              </div>
            )}
          </div>
          {selectedReceipt.swaps_verified > 0 && (
            <div style={{
              marginTop: '10px', padding: '6px 10px', borderRadius: '8px',
              backgroundColor: 'var(--success-bg)', display: 'inline-flex', alignItems: 'center', gap: '6px',
            }}>
              <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="var(--success)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                <polyline points="20 6 9 17 4 12"/>
              </svg>
              <span style={{ fontFamily: FONT, fontSize: FONT_2XS, fontWeight: 600, color: 'var(--success)' }}>
                {selectedReceipt.swaps_verified} swap{selectedReceipt.swaps_verified !== 1 ? 's' : ''} verified
              </span>
            </div>
          )}
        </div>

        {/* Confirmation prompt for low-confidence items */}
        {hasUnconfirmed && (
          <div style={{
            backgroundColor: 'var(--warning-bg)', borderRadius: '10px', padding: '14px 16px',
            border: '1px solid color-mix(in srgb, var(--warning) 30%, transparent)', marginBottom: '12px',
          }}>
            <div style={{ fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, color: 'var(--warning)', marginBottom: '8px' }}>
              Is this what you bought?
            </div>
            <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text)', lineHeight: '1.5', marginBottom: '12px' }}>
              {lowConfidenceItems.length === 1
                ? "I couldn't read one line clearly. Tap Yes if it's the item shown, or No if it isn't."
                : `I couldn't read ${lowConfidenceItems.length} lines clearly. For each, tap Yes if it's the item shown, or No if it isn't.`}
            </div>
            {lowConfidenceItems.map(item => (
              <div key={item.id} style={{
                display: 'flex', alignItems: 'center', justifyContent: 'space-between',
                padding: '8px 0', borderTop: '1px solid color-mix(in srgb, var(--warning) 30%, transparent)',
              }}>
                {/* The words may shrink below their content and wrap, so the buttons never leave the row. */}
                <div style={{ flex: 1, minWidth: 0, overflowWrap: 'anywhere' }}>
                  <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text)', fontWeight: 500 }}>
                    "{item.raw_text}"
                  </div>
                  <div style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', marginTop: '2px' }}>
                    = {item.matched_name}?
                  </div>
                </div>
                {/* 44px targets, 16px apart (DESIGN_SPEC.md, Touch Targets). Neutral means undecided. */}
                <div style={{ display: 'flex', gap: '16px', flexShrink: 0, marginLeft: '12px' }}>
                  <button
                    onClick={() => setConfirmingItems(prev => ({ ...prev, [item.id]: true }))}
                    aria-pressed={confirmingItems[item.id] === true}
                    style={{
                      width: '44px', height: '44px', borderRadius: '22px', border: 'none',
                      backgroundColor: confirmingItems[item.id] === true ? 'var(--success)' : 'var(--neutral-bg)',
                      color: confirmingItems[item.id] === true ? '#fff' : 'var(--text-secondary)',
                      cursor: 'pointer', display: 'flex', alignItems: 'center', justifyContent: 'center',
                    }}
                    aria-label={`Confirm ${item.matched_name}`}
                  >
                    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round">
                      <polyline points="20 6 9 17 4 12"/>
                    </svg>
                  </button>
                  <button
                    onClick={() => setConfirmingItems(prev => ({ ...prev, [item.id]: false }))}
                    aria-pressed={confirmingItems[item.id] === false}
                    style={{
                      width: '44px', height: '44px', borderRadius: '22px', border: 'none',
                      backgroundColor: confirmingItems[item.id] === false ? 'var(--error)' : 'var(--neutral-bg)',
                      color: confirmingItems[item.id] === false ? '#fff' : 'var(--text-secondary)',
                      cursor: 'pointer', display: 'flex', alignItems: 'center', justifyContent: 'center',
                    }}
                    aria-label={`Reject ${item.matched_name}`}
                  >
                    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round">
                      <line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>
                    </svg>
                  </button>
                </div>
              </div>
            ))}
            <button
              onClick={handleConfirmSubmit}
              disabled={saveDisabled}
              style={{
                width: '100%', marginTop: '12px', padding: '10px', borderRadius: '8px',
                border: 'none', backgroundColor: 'var(--brand)', color: '#fff',
                fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600,
                cursor: saveDisabled ? 'default' : 'pointer',
                opacity: saveDisabled ? 0.6 : 1,
              }}
            >
              {submitting ? 'Saving...' : 'Save'}
            </button>
            {saveFailed && (
              <div role="alert" style={{
                fontFamily: FONT, fontSize: FONT_XS, color: 'var(--error)', textAlign: 'center', marginTop: '8px',
              }}>
                That did not save. Try again.
              </div>
            )}
          </div>
        )}

        {/* Line items list */}
        {lineItemsLoading ? (
          <div style={{ padding: '20px', textAlign: 'center' }}>
            <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text-secondary)' }}>
              Loading items...
            </div>
          </div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '2px' }}>
            {lineItems.map(item => (
              <div key={item.id} style={{
                backgroundColor: 'var(--surface)', padding: '10px 14px',
                borderBottom: '1px solid var(--border)',
                display: 'flex', alignItems: 'center', justifyContent: 'space-between',
              }}>
                <div style={{ flex: 1 }}>
                  <div style={{
                    fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)', fontWeight: 500,
                    display: 'flex', alignItems: 'center', gap: '6px',
                  }}>
                    {item.raw_text}
                    {item.quantity > 1 && (
                      <span style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)' }}>
                        x{item.quantity}
                      </span>
                    )}
                  </div>
                  {item.matched_name && (
                    <div style={{
                      fontFamily: FONT, fontSize: FONT_2XS, marginTop: '2px',
                      color: item.confidence === 'high' ? 'var(--success)' :
                             item.confidence === 'medium' ? 'var(--warning)' :
                             item.confidence === 'rejected' ? 'var(--error)' : 'var(--text-secondary)',
                    }}>
                      {item.confidence === 'rejected' ? 'Not a match' :
                       `Matched: ${item.matched_name}`}
                    </div>
                  )}
                </div>
                <div style={{ fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, color: 'var(--text)', flexShrink: 0, marginLeft: '12px' }}>
                  {item.price_cents > 0 ? formatPrice(item.price_cents) : ''}
                </div>
              </div>
            ))}
            {lineItems.length === 0 && (
              <div style={{ padding: '20px', textAlign: 'center' }}>
                <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text-secondary)' }}>
                  No line items extracted yet. Processing may still be in progress.
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    )
  }

  // Receipt list view
  if (loading) {
    return (
      <div style={{ padding: '40px 20px', textAlign: 'center' }}>
        <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text-secondary)' }}>Loading receipts...</div>
      </div>
    )
  }

  if (receipts.length === 0) {
    // No accepted swaps — show empty state explaining swaps are needed first
    if (!hasAcceptedSwaps) {
      return (
        <div style={{
          ...layout.columnCenter,
          padding: '40px 20px', gap: '16px',
        }}>
          <PennyAvatar size={48} />
          <div style={{ ...text.heading, fontSize: FONT_MD, textAlign: 'center' }}>
            No receipts to snap yet
          </div>
          <div style={{ ...text.secondary, textAlign: 'center', lineHeight: '1.5', maxWidth: '280px' }}>
            Accept a swap on your shopping list first, then snap your receipt here to verify and earn your rebate.
          </div>
        </div>
      )
    }

    return (
      <div style={{
        ...layout.columnCenter,
        padding: '40px 20px', gap: '16px',
      }}>
        <PennyAvatar size={48} />
        <div style={{ ...text.heading, fontSize: FONT_MD, textAlign: 'center' }}>
          No receipts yet
        </div>
        <div style={{ ...text.secondary, textAlign: 'center', lineHeight: '1.5', maxWidth: '280px' }}>
          Snap a photo of your grocery receipt and I'll match the items to your list and verify your swaps.
        </div>
        <button
          onClick={onSnapReceipt}
          style={{
            backgroundColor: 'var(--brand)', color: '#fff', border: 'none', borderRadius: '10px',
            padding: '12px 24px', fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, cursor: 'pointer',
            marginTop: '4px', display: 'flex', alignItems: 'center', gap: '8px',
          }}
        >
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"/>
            <circle cx="12" cy="13" r="4"/>
          </svg>
          Snap your receipt
        </button>
      </div>
    )
  }

  return (
    <div style={{ padding: '0 16px 20px' }}>
      {/* Snap receipt button at top */}
      <button
        onClick={onSnapReceipt}
        style={{
          width: '100%', margin: '12px 0', padding: '12px', borderRadius: '10px',
          border: '1px solid var(--brand)', backgroundColor: 'color-mix(in srgb, var(--brand) 3%, transparent)',
          fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: 'var(--brand)',
          cursor: 'pointer', display: 'flex', alignItems: 'center', justifyContent: 'center', gap: '8px',
        }}
      >
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
          <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"/>
          <circle cx="12" cy="13" r="4"/>
        </svg>
        Snap new receipt
      </button>

      {/* Receipt list */}
      <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
        {receipts.map(receipt => (
          <button
            key={receipt.id}
            onClick={() => openReceipt(receipt)}
            style={{
              width: '100%', backgroundColor: 'var(--surface)', borderRadius: '10px', padding: '14px 16px',
              border: '1px solid var(--border)', cursor: 'pointer', textAlign: 'left' as const,
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
              <div style={{ flex: 1 }}>
                <div style={{ fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, color: 'var(--text)' }}>
                  {receipt.store_name || 'Receipt'}
                </div>
                <div style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', marginTop: '3px' }}>
                  {formatDate(receipt.transaction_date || receipt.created_at)}
                </div>
                <div style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', marginTop: '2px' }}>
                  {receipt.items_found} items · {receipt.items_matched} matched
                </div>
              </div>
              <div style={{ textAlign: 'right', flexShrink: 0, marginLeft: '12px' }}>
                {receipt.total_cents > 0 && (
                  <div style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: 'var(--text)', fontVariantNumeric: 'tabular-nums' }}>
                    {formatPrice(receipt.total_cents)}
                  </div>
                )}
                {receipt.swaps_verified > 0 && (
                  <div style={{
                    marginTop: '4px', padding: '2px 8px', borderRadius: '10px',
                    backgroundColor: 'var(--success-bg)', display: 'inline-flex', alignItems: 'center', gap: '4px',
                  }}>
                    <svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="var(--success)" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round">
                      <polyline points="20 6 9 17 4 12"/>
                    </svg>
                    <span style={{ fontFamily: FONT, fontSize: '0.8125rem', fontWeight: 600, color: 'var(--success)' }}>
                      {receipt.swaps_verified} verified
                    </span>
                  </div>
                )}
              </div>
            </div>
          </button>
        ))}
      </div>
    </div>
  )
}
