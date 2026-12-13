import { useState, useEffect, useRef } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { BrandLogo } from './BrandLogo'
import { StatusBadge } from './StatusBadge'
import { fetchAPI } from '../api'
import { FONT, FONT_2XS, FONT_XS, FONT_BASE, FONT_MD, FONT_2XL, layout, text } from '../styles'

interface EarningTransaction {
  id: number
  offer_brand: string
  offer_product: string
  competitor_product: string
  original_item_name: string
  amount_cents: number
  status: string
  created_at: string
  attachment_path: string
}

interface EarningsData {
  transactions: EarningTransaction[]
  total_cents: number
  pending_cents: number
  paid_cents: number
  display_amount: string
}

interface EarningsScreenProps {
  onBack: () => void
  onViewReceipts?: () => void
  onGoToList?: () => void
  onEarningsLoaded?: (totalCents: number) => void
}

type DaysFilter = 0 | 7 | 30 | 90

// PostgreSQL timestamps arrive as RFC 3339 with a zone ("2026-11-05T12:00:00.123456Z",
// "...+00:00"), which Date parses as is. Rows from the SQLite days are zone-less
// ("2026-11-03 10:00:00") and are UTC; say so, since browsers disagree on what a
// zone-less string means. Anything unreadable gives null, never "Invalid Date".
function parseServerDate(value: string): Date | null {
  if (!value) return null
  const zoneless = /^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?$/.test(value)
  let d = new Date(zoneless ? value.replace(' ', 'T') + 'Z' : value)
  if (isNaN(d.getTime())) d = new Date(value.replace(' ', 'T'))
  return isNaN(d.getTime()) ? null : d
}

// The row caption for a rebate whose swap ended before the receipt came in
// (PANEL-C, owner decision 8). The row is the only place a shopper is told.
const ENDED_CAPTION = "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."

export function EarningsScreen({ onViewReceipts, onGoToList, onEarningsLoaded }: EarningsScreenProps) {
  const [data, setData] = useState<EarningsData | null>(null)
  const [loading, setLoading] = useState(true)
  const [daysFilter, setDaysFilter] = useState<DaysFilter>(0)
  const [uploadingId, setUploadingId] = useState<number | null>(null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const uploadTargetId = useRef<number | null>(null)

  const loadEarnings = async (days: DaysFilter) => {
    setLoading(true)
    const url = days > 0 ? `/api/earnings?days=${days}` : '/api/earnings'
    const result = await fetchAPI(url)
    if (result && !Array.isArray(result)) {
      const totalCents = (result.total_cents as number) || 0
      setData({
        transactions: (result.transactions as EarningTransaction[]) || [],
        total_cents: totalCents,
        pending_cents: (result.pending_cents as number) || 0,
        paid_cents: (result.paid_cents as number) || 0,
        display_amount: (result.display_amount as string) || '$0.00',
      })
      // Sync header badge with earnings total (unfiltered only)
      if (days === 0 && onEarningsLoaded) {
        onEarningsLoaded(totalCents)
      }
    }
    setLoading(false)
  }

  useEffect(() => {
    loadEarnings(daysFilter)
  }, [daysFilter]) // eslint-disable-line react-hooks/exhaustive-deps

  const handleFilterChange = (days: DaysFilter) => {
    setDaysFilter(days)
  }

  const handleUploadClick = (id: number) => {
    uploadTargetId.current = id
    fileInputRef.current?.click()
  }

  const handleFileChange = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    const targetId = uploadTargetId.current
    if (!file || !targetId) return

    setUploadingId(targetId)
    const formData = new FormData()
    formData.append('file', file)

    try {
      const res = await fetch(`/api/earnings/${targetId}/upload`, {
        method: 'POST',
        body: formData,
      })
      if (res.ok) {
        // Refresh data to show updated attachment
        await loadEarnings(daysFilter)
      }
    } catch {
      // silently fail
    } finally {
      setUploadingId(null)
      uploadTargetId.current = null
      if (fileInputRef.current) fileInputRef.current.value = ''
    }
  }

  const formatDate = (dateStr: string) => {
    const d = parseServerDate(dateStr)
    return d ? d.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' }) : ''
  }

  const STATUS_MAP: Record<string, { label: string; variant: 'neutral' | 'info' | 'success' }> = {
    pending: { label: 'Coming', variant: 'neutral' },
    issued: { label: 'Issued', variant: 'info' },
    paid: { label: 'Paid', variant: 'success' },
    ended: { label: 'Ended', variant: 'neutral' },
  }

  if (loading && !data) {
    return (
      <div style={{ padding: '40px 20px', textAlign: 'center' }} aria-live="polite" aria-busy="true">
        <div style={text.secondary}>Loading earnings...</div>
      </div>
    )
  }

  const isEmpty = !data || data.transactions.length === 0

  return (
    <div style={{ padding: '0 16px 20px' }}>
      {/* Hidden file input for uploads */}
      <input
        ref={fileInputRef}
        type="file"
        accept="image/*,.pdf"
        onChange={handleFileChange}
        style={{ display: 'none' }}
        aria-label="Upload receipt image or PDF"
      />

      {/* Summary — Total is the hero; Pending and Paid are quiet context */}
      <div style={{ margin: '16px 0' }}>
        <div style={{
          padding: '16px', borderRadius: '12px', backgroundColor: 'var(--surface)',
          border: '1px solid var(--border)',
        }}>
          <div style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: 'var(--text-secondary)' }}>
            Total earned
          </div>
          <div data-total style={{ fontFamily: FONT, fontSize: FONT_2XL, fontWeight: 600, color: 'var(--brand)', lineHeight: 1.2, fontVariantNumeric: 'tabular-nums' }}>
            ${((data?.total_cents || 0) / 100).toFixed(2)}
          </div>
        </div>
        <div style={{ ...layout.rowGap, marginTop: '8px' }}>
          {[
            { label: 'Coming', cents: data?.pending_cents || 0, color: 'var(--text-secondary)', icon: <circle cx="12" cy="12" r="10" /> , extra: <polyline points="12 6 12 12 16 14" /> },
            { label: 'Paid', cents: data?.paid_cents || 0, color: 'var(--brand)', icon: <polyline points="20 6 9 17 4 12" />, extra: null },
          ].map(card => (
            <div key={card.label} style={{
              flex: 1, padding: '12px', borderRadius: '12px', backgroundColor: 'var(--surface)',
              border: '1px solid var(--border)',
            }}>
              <div style={{ ...layout.row, gap: '4px', fontFamily: FONT, fontSize: FONT_2XS, color: card.color }}>
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">{card.icon}{card.extra}</svg>
                {card.label}
              </div>
              <div style={{ fontFamily: FONT, fontSize: FONT_MD, fontWeight: 600, color: card.color, fontVariantNumeric: 'tabular-nums' }}>
                ${(card.cents / 100).toFixed(2)}
              </div>
            </div>
          ))}
        </div>
        <div style={{ ...text.caption, padding: '8px 4px 0' }}>
          Paid is money we have sent you. Coming money can change if a trip is cancelled.
        </div>
      </div>

      {/* Time filter pills */}
      <div style={{ ...layout.rowGap, marginBottom: '16px' }}>
        {([0, 7, 30, 90] as DaysFilter[]).map(d => (
          <button
            key={d}
            onClick={() => handleFilterChange(d)}
            style={{
              flex: 1, padding: '8px 0', borderRadius: '20px', border: '1px solid var(--border)',
              backgroundColor: daysFilter === d ? 'var(--brand)' : 'var(--surface)',
              color: daysFilter === d ? '#fff' : 'var(--text)',
              fontFamily: FONT, fontSize: FONT_XS, fontWeight: 500, cursor: 'pointer',
            }}
          >
            {d === 0 ? 'All' : `${d}d`}
          </button>
        ))}
      </div>

      {/* Empty state */}
      {isEmpty ? (
        <div style={{
          ...layout.columnCenter,
          padding: '40px 20px', gap: '16px',
        }}>
          <PennyAvatar size={48} />
          <div style={{ ...text.heading, fontSize: FONT_MD, textAlign: 'center' }}>
            Try a deal and get paid.
          </div>
          <div style={{ ...text.secondary, textAlign: 'center', lineHeight: '1.5', maxWidth: '280px' }}>
            Swap one item and I'll log your rebate here.
          </div>
          {onGoToList && (
            <button
              onClick={onGoToList}
              style={{
                backgroundColor: 'var(--brand)', color: '#fff', border: 'none', borderRadius: '10px',
                padding: '12px 24px', fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, cursor: 'pointer',
                marginTop: '4px',
              }}
            >
              Go to my list
            </button>
          )}
          <div style={{ ...text.caption, textAlign: 'center' }}>
            Deal suggestions appear when you add items to your list
          </div>
        </div>
      ) : (
        /* Transaction cards */
        <div style={layout.columnGap}>
          {data!.transactions.map(tx => (
            <div key={tx.id} style={{
              backgroundColor: 'var(--surface)', borderRadius: '10px', padding: '14px 16px',
              border: '1px solid var(--border)',
            }}>
              <div style={{ display: 'flex', alignItems: 'flex-start', gap: '12px' }}>
                <BrandLogo brand={tx.offer_brand} size={44} />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={text.label}>
                    {tx.offer_brand} {tx.offer_product}
                  </div>
                  {tx.status === 'ended' ? (
                    <div data-ended-caption style={{ ...text.caption, marginTop: '2px', overflowWrap: 'anywhere' }}>
                      {ENDED_CAPTION}
                    </div>
                  ) : tx.competitor_product && (
                    <div style={{ ...text.caption, marginTop: '2px' }}>
                      Switched from {tx.competitor_product}
                    </div>
                  )}
                  {formatDate(tx.created_at) && (
                    <div style={{ fontFamily: FONT, fontSize: '0.6875rem', color: 'var(--text-secondary)', marginTop: '4px' }}>
                      {formatDate(tx.created_at)}
                    </div>
                  )}
                </div>
                <div style={{ textAlign: 'right', flexShrink: 0 }}>
                  {tx.status === 'ended' ? (
                    <div data-ended-amount style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: 'var(--text-secondary)', fontVariantNumeric: 'tabular-nums' }}>
                      <s aria-hidden="true">${(tx.amount_cents / 100).toFixed(2)}</s>
                      <span className="sr-only">No rebate</span>
                    </div>
                  ) : (
                    <div style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: tx.status === 'pending' ? 'var(--text-secondary)' : 'var(--brand)', fontVariantNumeric: 'tabular-nums' }}>
                      ${(tx.amount_cents / 100).toFixed(2)}
                    </div>
                  )}
                  <div style={{ marginTop: '4px' }}><StatusBadge label={(STATUS_MAP[tx.status] || STATUS_MAP.pending).label} variant={(STATUS_MAP[tx.status] || STATUS_MAP.pending).variant} /></div>
                </div>
              </div>

              {/* Upload / attachment indicator (none on an ended row: no rebate to claim) */}
              {tx.status !== 'ended' && <div style={{ ...layout.rowGap, marginTop: '10px' }}>
                {tx.attachment_path ? (
                  <span style={{
                    ...layout.row, ...text.caption, color: 'var(--success)', fontWeight: 500,
                    gap: '4px',
                  }}>
                    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                      <polyline points="20 6 9 17 4 12"/>
                    </svg>
                    Receipt uploaded
                  </span>
                ) : (
                  <button
                    onClick={() => handleUploadClick(tx.id)}
                    disabled={uploadingId === tx.id}
                    style={{
                      ...layout.row, ...text.caption, color: 'var(--brand)', fontWeight: 500,
                      background: 'none', border: '1px solid var(--brand)', borderRadius: '6px',
                      padding: '4px 10px', cursor: 'pointer', gap: '4px',
                      opacity: uploadingId === tx.id ? 0.5 : 1,
                    }}
                  >
                    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
                      <polyline points="17 8 12 3 7 8"/>
                      <line x1="12" y1="3" x2="12" y2="15"/>
                    </svg>
                    {uploadingId === tx.id ? 'Uploading...' : 'Upload receipt'}
                  </button>
                )}
              </div>}
            </div>
          ))}
        </div>
      )}

      {/* View receipts link */}
      {onViewReceipts && (
        <button
          onClick={onViewReceipts}
          style={{
            ...layout.rowCenter, ...text.secondary, fontWeight: 500,
            width: '100%', marginTop: '8px', padding: '12px', borderRadius: '10px',
            border: '1px solid var(--border)', backgroundColor: 'var(--surface)',
            cursor: 'pointer', gap: '8px',
          }}
        >
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--text-secondary)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/>
            <polyline points="14 2 14 8 20 8"/>
            <line x1="16" y1="13" x2="8" y2="13"/>
            <line x1="16" y1="17" x2="8" y2="17"/>
          </svg>
          View receipts
        </button>
      )}
    </div>
  )
}
