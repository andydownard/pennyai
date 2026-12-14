import { useState, useEffect, useRef } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { BrandLogo } from './BrandLogo'
import { StatusBadge } from './StatusBadge'
import { fetchAPI, fetchAction, newAttemptKey } from '../api'
import { FONT, FONT_BASE, FONT_LG, FONT_2XL, Z_MODAL, buttons, layout, text } from '../styles'

// The Balance page. The server owns every number and every state: Coming
// (needs a receipt, or checked and waiting for its date), Available, Sending
// and Paid. A row says Paid, and Penny says "Your $X is in Venmo." once, only
// after an admin confirmed the Venmo transfer. The first Cash out asks for the
// Venmo username; later ones use the saved one.

type RebateState = 'needs_receipt' | 'needs_ok' | 'checking' | 'checked' | 'waiting_funding' | 'available' | 'sending' | 'paid' | 'ended'

interface EarningTransaction {
  id: number
  offer_brand: string
  offer_product: string
  competitor_product: string
  original_item_name: string
  amount_cents: number
  status: string
  state?: RebateState
  created_at: string
  attachment_path: string
  available_on?: string
  receipt_due?: string
  paid_at?: string
  sent_to?: string
  /** needs_ok: the receipt whose line waits for the shopper's OK. */
  review_receipt_id?: number
}

interface PayoutSummary {
  payout_id: number
  status: 'sending' | 'paid' | 'failed'
  amount_cents: number
  venmo_username: string
}

interface EarningsData {
  transactions: EarningTransaction[]
  total_cents: number
  available_cents: number
  coming_cents: number
  needs_receipt_cents: number
  sending_cents: number
  paid_cents: number
  venmo_username: string
  last_payout: PayoutSummary | null
  failed_payouts: PayoutSummary[]
  celebrate: PayoutSummary | null
  cashout_enabled: boolean
}

interface EarningsScreenProps {
  onBack: () => void
  onViewReceipts?: () => void
  /** Opens one receipt, where a line waits for the shopper's OK. */
  onOpenReceipt?: (receiptId: number) => void
  onGoToList?: () => void
  onEarningsLoaded?: (totalCents: number) => void
}

// PostgreSQL timestamps arrive as RFC 3339 with a zone ("2026-11-05T12:00:00.123456Z",
// "...+00:00"), which Date parses as is. Rows from the SQLite days are zone-less
// ("2026-11-03 10:00:00") and are UTC; say so, since browsers disagree on what a
// zone-less string means. Anything unreadable gives null, never "Invalid Date".
function parseServerDate(value: string | undefined): Date | null {
  if (!value) return null
  const zoneless = /^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?$/.test(value)
  let d = new Date(zoneless ? value.replace(' ', 'T') + 'Z' : value)
  if (isNaN(d.getTime())) d = new Date(value.replace(' ', 'T'))
  return isNaN(d.getTime()) ? null : d
}

const formatDate = (value: string | undefined) => {
  const d = parseServerDate(value)
  return d ? d.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' }) : ''
}

const formatDay = (value: string | undefined) => {
  const d = parseServerDate(value)
  return d ? d.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' }) : ''
}

const money = (cents: number) => `$${(cents / 100).toFixed(2)}`

// The row caption for a rebate whose swap ended before the receipt came in
// (PANEL-C, owner decision 8). The row is the only place a shopper is told.
const ENDED_CAPTION = "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."

// An older server sends no state; read it from the status.
function stateOf(tx: EarningTransaction): RebateState {
  if (tx.state) return tx.state
  switch (tx.status) {
    case 'ended': return 'ended'
    case 'paid': return 'paid'
    case 'issued': return 'sending'
    case 'verified': return 'checked'
    default: return 'needs_receipt'
  }
}

const BADGE: Record<RebateState, { label: string; variant: 'neutral' | 'info' | 'success' }> = {
  needs_receipt: { label: 'Coming', variant: 'neutral' },
  needs_ok: { label: 'Coming', variant: 'neutral' },
  waiting_funding: { label: 'Coming', variant: 'neutral' },
  checking: { label: 'Coming', variant: 'neutral' },
  checked: { label: 'Coming', variant: 'neutral' },
  available: { label: 'Available', variant: 'info' },
  sending: { label: 'Sending', variant: 'neutral' },
  paid: { label: 'Paid', variant: 'success' },
  ended: { label: 'Ended', variant: 'neutral' },
}

const card: React.CSSProperties = {
  backgroundColor: 'var(--surface)', border: '1px solid var(--border)', borderRadius: '12px',
}
const primaryBtn: React.CSSProperties = { ...buttons.primary, minHeight: '44px', padding: '12px', fontSize: FONT_BASE }
const sheet: React.CSSProperties = {
  position: 'fixed', left: 0, right: 0, bottom: 0, zIndex: Z_MODAL + 1, maxWidth: '480px', margin: '0 auto',
  backgroundColor: 'var(--surface)', borderRadius: '16px 16px 0 0', padding: '20px 16px 28px',
  boxShadow: '0 -4px 20px rgba(0,0,0,0.15)',
}
const scrim: React.CSSProperties = { position: 'fixed', inset: 0, zIndex: Z_MODAL, backgroundColor: 'rgba(0,0,0,0.35)' }
// A refusal said inside a sheet, where the shopper is looking.
const sheetError: React.CSSProperties = { ...text.caption, color: 'var(--error)', marginTop: '8px' }

function CloseButton({ onClose }: { onClose: () => void }) {
  return (
    <button aria-label="Close" onClick={onClose} style={{ ...buttons.icon, position: 'absolute', top: '8px', right: '8px', color: 'var(--text-secondary)' }}>
      <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
        <line x1="18" y1="6" x2="6" y2="18" /><line x1="6" y1="6" x2="18" y2="18" />
      </svg>
    </button>
  )
}

export function EarningsScreen({ onViewReceipts, onOpenReceipt, onGoToList, onEarningsLoaded }: EarningsScreenProps) {
  const [data, setData] = useState<EarningsData | null>(null)
  const [loading, setLoading] = useState(true)
  const [detailId, setDetailId] = useState<number | null>(null)
  const [venmoOpen, setVenmoOpen] = useState(false)
  // The sheet only saves the username ("Change"), without cashing out.
  const [changeOnly, setChangeOnly] = useState(false)
  const [draft, setDraft] = useState('')
  const [sending, setSending] = useState(false)
  const [error, setError] = useState('')
  const [uploadingId, setUploadingId] = useState<number | null>(null)
  // Why the last receipt upload failed, and the row it was for.
  const [uploadError, setUploadError] = useState<{ id: number; text: string } | null>(null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const uploadTargetId = useRef<number | null>(null)
  const celebrated = useRef<number | null>(null)
  const attemptKey = useRef<string | null>(null)

  const loadEarnings = async () => {
    const result = await fetchAPI('/api/earnings')
    if (result && !Array.isArray(result)) {
      const r = result as Record<string, unknown>
      const num = (k: string) => (typeof r[k] === 'number' ? (r[k] as number) : 0)
      const totalCents = num('total_cents')
      setData({
        transactions: (r.transactions as EarningTransaction[]) || [],
        total_cents: totalCents,
        available_cents: num('available_cents'),
        coming_cents: typeof r.coming_cents === 'number' ? (r.coming_cents as number) : num('pending_cents'),
        needs_receipt_cents: num('needs_receipt_cents'),
        sending_cents: num('sending_cents'),
        paid_cents: num('paid_cents'),
        venmo_username: (r.venmo_username as string) || '',
        cashout_enabled: r.cashout_enabled === true,
        last_payout: (r.last_payout as PayoutSummary) || null,
        failed_payouts: Array.isArray(r.failed_payouts) ? (r.failed_payouts as PayoutSummary[]) : [],
        celebrate: (r.celebrate as PayoutSummary) || null,
      })
      onEarningsLoaded?.(totalCents)
    }
    setLoading(false)
  }

  useEffect(() => {
    loadEarnings()
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Penny says "Your $X is in Venmo." once per confirmed payout: the server
  // records that she said it, so a reload does not repeat it.
  const celebrate = data?.celebrate
  useEffect(() => {
    if (!celebrate || celebrated.current === celebrate.payout_id) return
    celebrated.current = celebrate.payout_id
    fetchAction(`/api/earnings/payouts/${celebrate.payout_id}/seen`, { method: 'POST' }).catch(() => {})
  }, [celebrate])

  // Escape closes an open sheet.
  useEffect(() => {
    if (detailId === null && !venmoOpen) return
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') { setDetailId(null); setVenmoOpen(false) } }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [detailId, venmoOpen])

  const handle = data?.venmo_username || ''
  const available = data?.available_cents || 0
  // Every failed payout to the username still saved, not just the latest.
  const failedPayouts = data?.failed_payouts || []
  const lastFailed = failedPayouts.length > 0 && available > 0

  const openVenmo = (onlyChange = false) => {
    setDraft(handle)
    setError('')
    setDetailId(null)
    setChangeOnly(onlyChange)
    setVenmoOpen(true)
  }

  // "Change": saves the username only. The server also redirects a payout no
  // admin has claimed yet.
  const saveVenmo = async (username: string) => {
    if (sending) return
    setSending(true)
    setError('')
    const res = await fetchAction('/api/earnings/venmo', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ venmo_username: username }),
    })
    setSending(false)
    if (!res.ok) { setError(res.error || 'Something went wrong. Try again.'); return }
    setVenmoOpen(false)
    await loadEarnings()
  }

  // One request: the server saves the username (when given) and assigns only
  // verified, due rebates to a payout. expected_total_cents is what the
  // shopper saw; if it changed, the server refuses and we reload.
  const cashOut = async (username?: string) => {
    if (sending) return
    setSending(true)
    setError('')
    // One key per attempt: a retry after a lost answer reuses it, so the
    // server answers with that attempt's payout instead of starting another.
    if (!attemptKey.current) attemptKey.current = newAttemptKey()
    const body: Record<string, unknown> = { idempotency_key: attemptKey.current, expected_total_cents: available }
    if (username !== undefined) body.venmo_username = username
    else body.confirm_venmo_username = handle
    const res = await fetchAction('/api/earnings/cashout', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
    })
    setSending(false)
    // The server answered (not a network error): this attempt is over.
    if (res.status !== 0) attemptKey.current = null
    if (res.ok) {
      setVenmoOpen(false)
      setDetailId(null)
      await loadEarnings()
      return
    }
    if (res.status === 400) {
      // No saved username, or the one typed is not a Venmo username.
      setError(username !== undefined ? res.error || 'Check the username.' : '')
      if (!venmoOpen) openVenmo()
      return
    }
    setError(res.error || 'Something went wrong. Try again.')
    if (res.status === 409) await loadEarnings()
  }

  const cashTap = () => {
    if (!handle || lastFailed) openVenmo()
    else cashOut()
  }

  const handleFileChange = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    const targetId = uploadTargetId.current
    if (!file || !targetId) return
    setUploadingId(targetId)
    setUploadError(null)
    const formData = new FormData()
    formData.append('file', file)
    try {
      // fetchAction never rejects: a refusal or a lost request comes back with the words to show.
      const res = await fetchAction(`/api/earnings/${targetId}/upload`, { method: 'POST', body: formData })
      if (res.ok) await loadEarnings()
      else setUploadError({ id: targetId, text: res.error || 'Something went wrong. Try again.' })
    } finally {
      setUploadingId(null)
      uploadTargetId.current = null
      if (fileInputRef.current) fileInputRef.current.value = ''
    }
  }

  if (loading && !data) {
    return (
      <div style={{ padding: '40px 20px', textAlign: 'center' }} aria-live="polite" aria-busy="true">
        <div style={text.secondary}>Loading balance...</div>
      </div>
    )
  }

  if (!data) {
    return (
      <div style={{ ...layout.columnCenter, padding: '40px 20px', gap: '12px' }} role="alert">
        <div style={text.body}>Penny couldn't load your balance.</div>
        <button onClick={() => { setLoading(true); loadEarnings() }} style={{ ...primaryBtn, width: 'auto', padding: '12px 24px' }}>Try again</button>
      </div>
    )
  }

  const txs = data.transactions
  if (txs.length === 0) {
    return (
      <div style={{ ...layout.columnCenter, padding: '40px 20px', gap: '12px' }}>
        <PennyAvatar size={48} />
        <div style={{ ...text.heading, textAlign: 'center' }}>Try a deal and get paid.</div>
        <div style={{ ...text.secondary, textAlign: 'center', lineHeight: '1.5', maxWidth: '280px' }}>
          Take a swap on your list. Add your receipt, and the money shows up here.
        </div>
        {onGoToList && (
          <button onClick={onGoToList} style={{ ...primaryBtn, width: 'auto', padding: '12px 24px' }}>Go to my list</button>
        )}
      </div>
    )
  }

  const sendingCents = data.sending_cents
  const sendingTo = data.last_payout?.status === 'sending' ? data.last_payout.venmo_username : handle
  const cashLabel = lastFailed ? 'Fix Venmo username' : handle ? `Send ${money(available)} to @${handle}` : `Cash out ${money(available)}`
  // Until SHOPPER_CASHOUT_ENABLED is on, the balance shows but Cash out waits.
  const cashOpen = data.cashout_enabled
  const cashCaption = available > 0 && !cashOpen ? 'Cash out opens soon.'
    : lastFailed
    ? `Your ${money(failedPayouts.reduce((sum, f) => sum + f.amount_cents, 0))} is back in your balance. Fix the username and we send it again.`
    : sendingCents > 0 && available === 0 ? 'It shows as Paid once Venmo confirms.'
    : available > 0 ? (handle ? `Goes to @${handle} on Venmo.` : 'Goes to your Venmo.')
    : 'Nothing to cash out right now.'

  // The Coming card: what still needs the shopper, or when it lands.
  const nextRelease = txs.filter(t => stateOf(t) === 'checked' && t.available_on)
    .map(t => t.available_on!).sort((a, b) => (parseServerDate(a)?.getTime() || 0) - (parseServerDate(b)?.getTime() || 0))[0]
  const receiptDue = txs.filter(t => stateOf(t) === 'needs_receipt' && t.receipt_due)
    .map(t => t.receipt_due!).sort((a, b) => (parseServerDate(a)?.getTime() || 0) - (parseServerDate(b)?.getTime() || 0))[0]
  const needsReceipt = data.needs_receipt_cents > 0 || txs.some(t => stateOf(t) === 'needs_receipt')
  // Rebates whose receipt is in with a line waiting for the shopper's OK: the
  // card asks for it first, and links to the receipt (PR 160 re-check item 8).
  const waitingOk = txs.filter(t => stateOf(t) === 'needs_ok')
  // The receipt a rebate's OK is asked on, opened in one tap; none without one.
  const openOkReceipt = (t: EarningTransaction | undefined) =>
    t?.review_receipt_id && onOpenReceipt ? () => onOpenReceipt(t.review_receipt_id!) : undefined
  const comingOkReceipt = openOkReceipt(waitingOk[0])
  // The Coming card's one button; outlined while Cash out is the page's primary action.
  const comingBtn: React.CSSProperties = { ...primaryBtn, marginTop: '10px', ...(available > 0 ? { backgroundColor: 'var(--surface)', color: 'var(--brand)', border: '1px solid var(--brand)' } : {}) }

  const rowSub = (t: EarningTransaction): string => {
    switch (stateOf(t)) {
      case 'needs_receipt': return t.receipt_due ? `Needs a receipt by ${formatDay(t.receipt_due)}` : 'Needs a receipt'
      case 'checked': return t.available_on ? `Checked · Available ${formatDay(t.available_on)}` : 'Checked'
      case 'waiting_funding': return 'Checked · Waiting on the brand'
      case 'needs_ok': return 'Receipt in · Needs your OK'
      case 'checking': return 'Receipt in · Penny is checking it'
      case 'available': return 'Ready to send'
      case 'sending': return t.sent_to ? `Sending to @${t.sent_to}` : 'Sending'
      case 'paid': return [formatDay(t.paid_at), t.sent_to ? `Sent to @${t.sent_to}` : 'Sent'].filter(Boolean).join(' · ')
      default: return ''
    }
  }
  const amountOf = (t: EarningTransaction) => (stateOf(t) === 'needs_receipt' ? 'Up to ' : '') + money(t.amount_cents)

  const detail = txs.find(t => t.id === detailId)

  return (
    <div style={{ padding: '0 16px 20px' }}>
      <input ref={fileInputRef} type="file" accept="image/*,.pdf" onChange={handleFileChange} style={{ display: 'none' }} aria-label="Upload receipt image or PDF" />

      {/* Penny speaks once, only after the transfer is confirmed */}
      {celebrate && detailId === null && !venmoOpen && (
        <div role="status" style={{ ...card, ...layout.rowGap, gap: '12px', padding: '12px 16px', marginTop: '16px' }}>
          <PennyAvatar size={44} />
          <span style={{ ...text.body, flex: 1 }}>Your {money(celebrate.amount_cents)} is in Venmo.</span>
        </div>
      )}

      {/* Available balance: the one primary action on the page */}
      <div style={{ ...card, padding: '24px 16px', marginTop: '16px', textAlign: 'center' }}>
        <div style={text.caption}>Available balance</div>
        <div data-total style={{ fontFamily: FONT, fontSize: FONT_2XL, fontWeight: 600, color: 'var(--brand)', margin: '4px 0 16px', fontVariantNumeric: 'tabular-nums' }}>
          {money(available)}
        </div>
        {lastFailed && failedPayouts.map(f => (
          <div key={f.payout_id} role="alert" style={{ ...text.label, color: 'var(--error)', marginBottom: '12px' }}>
            Venmo couldn't send {money(f.amount_cents)} to @{f.venmo_username}.
          </div>
        ))}
        {available > 0 && cashOpen && (
          <button onClick={cashTap} disabled={sending} style={{ ...primaryBtn, opacity: sending ? 0.6 : 1 }}>
            {sending ? 'Sending...' : cashLabel}
          </button>
        )}
        {sendingCents > 0 && (
          <div role="status" style={{ ...layout.rowCenter, gap: '8px', marginTop: available > 0 ? '12px' : 0, ...text.body }}>
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--text-secondary)" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
              <circle cx="12" cy="12" r="10" /><polyline points="12 6 12 12 16 14" />
            </svg>
            <span>Sending {money(sendingCents)}{sendingTo ? ` to @${sendingTo}` : ''}.</span>
          </div>
        )}
        {error && !venmoOpen && <div role="alert" style={{ ...text.caption, color: 'var(--error)', marginTop: '10px' }}>{error}</div>}
        <div style={{ ...text.caption, marginTop: '10px' }}>
          {cashCaption}
          {handle && !lastFailed && (
            <button onClick={() => openVenmo(true)} aria-label="Change Venmo username"
              style={{ ...buttons.reset, ...text.caption, color: 'var(--brand)', fontWeight: 600, marginLeft: '6px', minHeight: '44px', padding: '0 4px' }}>
              Change
            </button>
          )}
        </div>
      </div>

      {data.coming_cents > 0 && (
        <div style={{ ...card, padding: '14px 16px', marginTop: '12px', backgroundColor: 'var(--brand-tint)' }}>
          <div style={text.label}>{needsReceipt ? 'Up to ' : ''}{money(data.coming_cents)} coming.</div>
          <div style={{ ...text.caption, marginTop: '2px' }}>
            {waitingOk.length > 0
              ? (waitingOk.length === 1 ? 'One item needs your OK.' : `${waitingOk.length} items need your OK.`)
              : needsReceipt
              ? (receiptDue ? `Add your receipt by ${formatDay(receiptDue)}.` : 'Add your receipt so Penny can check it.')
              : nextRelease ? `Penny checked your receipt. It moves to your balance on ${formatDay(nextRelease)}.`
              : txs.some(t => stateOf(t) === 'checking') ? 'Penny is checking your receipt. No action needed.'
              : 'Penny checked your receipt. No action needed.'}
          </div>
          {comingOkReceipt ? (
            <button onClick={comingOkReceipt} style={comingBtn}>Check your receipt</button>
          ) : needsReceipt && onViewReceipts && (
            <button onClick={onViewReceipts} style={comingBtn}>Add receipt</button>
          )}
        </div>
      )}

      <div style={{ ...layout.rowBetween, margin: '24px 0 8px' }}>
        <div style={{ ...text.caption, fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.04em' }}>Activity</div>
        {data.paid_cents > 0 && <div style={text.caption}>Paid so far {money(data.paid_cents)}</div>}
      </div>
      <div style={layout.columnGap}>
        {txs.map(tx => {
          const st = stateOf(tx)
          const badge = BADGE[st]
          return (
            <button
              key={tx.id}
              onClick={() => setDetailId(tx.id)}
              aria-label={`${tx.offer_brand} ${tx.offer_product}, ${st === 'ended' ? 'No rebate' : amountOf(tx)}, ${badge.label}`}
              style={{ ...card, display: 'block', width: '100%', textAlign: 'left', padding: '14px 16px', minHeight: '44px', cursor: 'pointer', fontFamily: FONT }}
            >
              <span style={{ display: 'flex', alignItems: 'flex-start', gap: '12px' }}>
                <BrandLogo brand={tx.offer_brand} size={44} />
                <span style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: '2px' }}>
                  <span style={text.label}>{tx.offer_brand} {tx.offer_product}</span>
                  {st === 'ended'
                    ? <span data-ended-caption style={{ ...text.caption, overflowWrap: 'anywhere' }}>{ENDED_CAPTION}</span>
                    : <span style={text.caption}>{rowSub(tx)}</span>}
                  {formatDate(tx.created_at) && <span style={text.caption}>{formatDate(tx.created_at)}</span>}
                </span>
                <span style={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-end', gap: '4px', flexShrink: 0 }}>
                  {st === 'ended' ? (
                    <span data-ended-amount style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: 'var(--text-secondary)', fontVariantNumeric: 'tabular-nums' }}>
                      <s aria-hidden="true">{money(tx.amount_cents)}</s>
                      <span className="sr-only">No rebate</span>
                    </span>
                  ) : (
                    <span style={{ fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, color: st === 'needs_receipt' || st === 'checked' || st === 'sending' ? 'var(--text-secondary)' : 'var(--brand)', fontVariantNumeric: 'tabular-nums' }}>
                      {amountOf(tx)}
                    </span>
                  )}
                  <StatusBadge label={badge.label} variant={badge.variant} />
                </span>
              </span>
            </button>
          )
        })}
      </div>

      {onViewReceipts && (
        <button
          onClick={onViewReceipts}
          style={{ ...layout.rowCenter, ...text.secondary, width: '100%', marginTop: '16px', padding: '12px', minHeight: '44px', borderRadius: '10px', border: '1px solid var(--border)', backgroundColor: 'var(--surface)', cursor: 'pointer', gap: '8px' }}
        >
          View receipts
        </button>
      )}

      {detail && (
        <>
          <div style={scrim} onClick={() => setDetailId(null)} />
          <div role="dialog" aria-modal="true" aria-label={`${detail.offer_brand} ${detail.offer_product}`} style={sheet}>
            <CloseButton onClose={() => setDetailId(null)} />
            <div style={{ ...layout.rowGap, gap: '12px', paddingRight: '40px' }}>
              <BrandLogo brand={detail.offer_brand} size={44} />
              <div>
                <div style={text.heading}>{detail.offer_brand} {detail.offer_product}</div>
                <div style={text.secondary}>Sponsored · {detail.offer_brand}</div>
              </div>
            </div>
            <div style={{ fontFamily: FONT, fontSize: FONT_LG, fontWeight: 600, margin: '16px 0 6px', fontVariantNumeric: 'tabular-nums', color: 'var(--text)' }}>
              {stateOf(detail) === 'ended' ? 'No rebate' : amountOf(detail)}
            </div>
            <StatusBadge label={BADGE[stateOf(detail)].label} variant={BADGE[stateOf(detail)].variant} />
            <hr style={{ border: 0, borderTop: '1px solid var(--border)', margin: '16px 0' }} />
            <div style={{ ...text.caption, fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: '6px' }}>Next step</div>
            <DetailNext
              tx={detail}
              state={stateOf(detail)}
              cashLabel={cashLabel}
              cashOpen={cashOpen}
              onCash={cashTap}
              onAddReceipt={onViewReceipts}
              onOpenReceipt={openOkReceipt(detail)}
              onUpload={() => { uploadTargetId.current = detail.id; fileInputRef.current?.click() }}
              uploading={uploadingId === detail.id}
              uploadError={uploadError?.id === detail.id ? uploadError.text : ''}
            />
          </div>
        </>
      )}

      {venmoOpen && (
        <>
          <div style={scrim} onClick={() => setVenmoOpen(false)} />
          <div role="dialog" aria-modal="true" aria-label="Where should we send it?" style={sheet}>
            <CloseButton onClose={() => setVenmoOpen(false)} />
            <h2 style={{ ...text.heading, margin: '4px 0' }}>Where should we send it?</h2>
            <label htmlFor="venmo-username" style={{ ...text.secondary, display: 'block', marginBottom: '12px' }}>Your Venmo username</label>
            <div style={{ ...layout.rowGap, gap: '6px', border: '1.5px solid var(--border)', borderRadius: '12px', padding: '0 0 0 16px', minHeight: '48px', backgroundColor: 'var(--bg)' }}>
              <span aria-hidden="true" style={{ ...text.heading, color: 'var(--text-secondary)' }}>@</span>
              <input
                id="venmo-username"
                value={draft}
                onChange={e => setDraft(e.target.value)}
                placeholder="username"
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                style={{ flex: 1, minWidth: 0, minHeight: '44px', border: 0, background: 'transparent', outline: 0, fontFamily: FONT, fontSize: FONT_LG, padding: '12px 16px 12px 0', color: 'var(--text)' }}
              />
            </div>
            {error && <div role="alert" style={sheetError}>{error}</div>}
            <button
              onClick={() => { if (draft.trim()) (changeOnly ? saveVenmo(draft) : cashOut(draft)) }}
              disabled={!draft.trim() || sending}
              style={{ ...primaryBtn, marginTop: '16px', opacity: !draft.trim() || sending ? 0.5 : 1 }}
            >
              {changeOnly ? (sending ? 'Saving...' : 'Save') : sending ? 'Sending...' : `Send ${money(available)}`}
            </button>
            <div style={{ ...text.caption, textAlign: 'center', marginTop: '10px' }}>We save it once and only use it to pay you.</div>
          </div>
        </>
      )}
    </div>
  )
}

// DetailNext is the one next step for a row's state.
function DetailNext({ tx, state, cashLabel, cashOpen, onCash, onAddReceipt, onOpenReceipt, onUpload, uploading, uploadError }: {
  tx: EarningTransaction
  state: RebateState
  cashLabel: string
  cashOpen: boolean
  onCash: () => void
  onAddReceipt?: () => void
  /** needs_ok: opens the receipt whose line waits for the OK. */
  onOpenReceipt?: () => void
  onUpload: () => void
  uploading: boolean
  /** Why this row's last upload failed; '' when it did not. */
  uploadError: string
}) {
  const none = <div style={{ ...text.secondary, marginTop: '4px' }}>No action needed.</div>
  switch (state) {
    case 'needs_receipt':
      return (
        <>
          <div style={text.body}>Add your receipt so Penny can check it{tx.receipt_due ? ` by ${formatDay(tx.receipt_due)}` : ''}.</div>
          {onAddReceipt && <button onClick={onAddReceipt} style={{ ...primaryBtn, marginTop: '16px' }}>Add receipt</button>}
          {tx.attachment_path
            ? <div style={{ ...text.caption, color: 'var(--success)', marginTop: '10px' }}>Receipt uploaded</div>
            : <button onClick={onUpload} disabled={uploading} style={{ ...buttons.reset, ...text.secondary, minHeight: '44px', marginTop: '4px', textDecoration: 'underline' }}>
                {uploading ? 'Uploading...' : 'Upload receipt'}
              </button>}
          {uploadError && <div role="alert" style={sheetError}>{uploadError}</div>}
        </>
      )
    case 'needs_ok':
      return (
        <>
          <div style={text.body}>Your receipt is in. Penny needs your OK on one item.</div>
          {onOpenReceipt && <button onClick={onOpenReceipt} style={{ ...primaryBtn, marginTop: '16px' }}>Check your receipt</button>}
        </>
      )
    case 'checking':
      return <><div style={text.body}>Your receipt is in. Penny is checking it.</div>{none}</>
    case 'waiting_funding':
      return <><div style={text.body}>Penny checked your receipt. We are waiting on the brand's payment, so there is no date yet.</div>{none}</>
    case 'checked':
      return <><div style={text.body}>Penny checked your receipt.{tx.available_on ? ` It moves to your balance on ${formatDay(tx.available_on)}.` : ''}</div>{none}</>
    case 'available':
      if (!cashOpen) return <><div style={text.body}>It is in your balance. Cash out opens soon.</div>{none}</>
      return (
        <>
          <div style={text.body}>Ready to send to your Venmo.</div>
          <button onClick={onCash} style={{ ...primaryBtn, marginTop: '16px' }}>{cashLabel}</button>
        </>
      )
    case 'sending':
      return <><div style={text.body}>Sending{tx.sent_to ? ` to @${tx.sent_to}` : ''}. It shows as Paid once Venmo confirms.</div>{none}</>
    case 'paid':
      return <><div style={text.body}>Sent{tx.sent_to ? ` to @${tx.sent_to}` : ''}{tx.paid_at ? ` on ${formatDay(tx.paid_at)}` : ''}.</div>{none}</>
    case 'ended':
      return <div style={text.body}>{ENDED_CAPTION}</div>
    default:
      // A state this page does not know yet is never read as an ended swap.
      return none
  }
}
