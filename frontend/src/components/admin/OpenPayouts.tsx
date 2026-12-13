import { useState, useEffect } from 'react'
import { FONT } from '../../styles'
import { fetchAPI, fetchAction } from '../../api'
import { inputStyle } from './types'

// Payouts that are on their way. There is no Venmo API, so one admin at a
// time owns a payout:
//   1. "I'm sending this" claims it. Nothing is sent in Venmo before that.
//      The server answers with the recipient, frozen from now on.
//   2. The admin sends that amount to that recipient in Venmo.
//   3. Mark sent (the Venmo transaction id) or Mark failed (a listed reason).
// A claim lasts 30 minutes. Another admin's expired claim is taken over only
// after confirming, with a listed reason, that the money was not sent.

export interface OpenPayout {
  id: number
  user_id: string
  name: string
  email: string
  amount_cents: number
  venmo_username: string
  created_at: string
  rebate_count: number
  // '' | 'mine' | 'mine_expired' | 'other' | 'other_expired'
  claim: string
}

// The fixed failure reasons the server accepts (no free text).
const REASONS: { value: string; label: string }[] = [
  { value: 'username_not_found', label: 'Venmo username not found' },
  { value: 'payment_declined', label: 'Payment declined' },
  { value: 'returned', label: 'Payment returned' },
  { value: 'other', label: 'Other' },
]

// How the admin taking over an expired claim knows it was not sent.
const TAKEOVER: { value: string; label: string }[] = [
  { value: 'venmo_checked_not_sent', label: 'I checked Venmo: it was not sent' },
  { value: 'claimer_confirmed_not_sent', label: 'The other admin confirmed it was not sent' },
]

export function OpenPayouts({ refreshKey, showToast, onChanged }: {
  refreshKey: number
  showToast: (msg: string, type?: 'success' | 'error') => void
  /** Reloads both payout lists (pending and Sending). */
  onChanged?: () => void
}) {
  const [payouts, setPayouts] = useState<OpenPayout[]>([])
  const [loadFailed, setLoadFailed] = useState(false)
  const [refs, setRefs] = useState<Record<number, string>>({})
  const [reasons, setReasons] = useState<Record<number, string>>({})
  const [takeovers, setTakeovers] = useState<Record<number, string>>({})
  const [busy, setBusy] = useState<number | null>(null)

  // A failed load says so and offers Retry: an empty list must never hide
  // payouts that are on their way.
  const load = async () => {
    const data = await fetchAPI<OpenPayout[]>('/api/admin/payouts/open')
    if (Array.isArray(data)) { setPayouts(data); setLoadFailed(false) } else setLoadFailed(true)
  }
  useEffect(() => { load() }, [refreshKey]) // eslint-disable-line react-hooks/exhaustive-deps

  const run = async (p: OpenPayout, action: 'claim' | 'sent' | 'failed') => {
    if (busy !== null) return
    const ref = (refs[p.id] || '').trim()
    const reason = reasons[p.id] || ''
    const takeover = takeovers[p.id] || ''
    if (action === 'sent' && !ref) { showToast('Enter the Venmo transaction id first', 'error'); return }
    if (action === 'failed' && !reason) { showToast('Pick why it failed first', 'error'); return }
    if (action === 'claim' && p.claim === 'other_expired' && !takeover) { showToast('Confirm it was not sent first', 'error'); return }
    setBusy(p.id)
    try {
      const body = action === 'sent' ? { transfer_ref: ref } : action === 'failed' ? { reason } : (takeover ? { takeover_reason: takeover } : {})
      const res = await fetchAction(`/api/admin/payouts/${p.id}/${action}`,
        { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }, { readBody: true })
      if (res.status === 0) {
        // No answer: it may or may not have been recorded. Reload before anything else.
        showToast('No answer from the server. Check this payout in the reloaded list before you try again.', 'error')
        await load()
        return
      }
      if (!res.ok) {
        showToast(res.error || 'Failed to update payout', 'error')
        onChanged ? onChanged() : await load()
        return
      }
      if (action === 'claim') {
        // The server's recipient and amount are the ones to send, whatever this list showed.
        const got = (res.data || {}) as { venmo_username?: string; amount_cents?: number }
        const to = got.venmo_username || p.venmo_username
        const cents = typeof got.amount_cents === 'number' ? got.amount_cents : p.amount_cents
        setPayouts(prev => prev.map(x => (x.id === p.id ? { ...x, claim: 'mine', venmo_username: to, amount_cents: cents } : x)))
        showToast(`Send $${(cents / 100).toFixed(2)} to @${to} in Venmo now, then record the transaction id.`)
      } else {
        const amount = `$${(p.amount_cents / 100).toFixed(2)}`
        setPayouts(prev => prev.filter(x => x.id !== p.id))
        showToast(action === 'sent'
          ? `Marked ${amount} paid for ${p.name || 'user'}`
          : `Payout failed. ${amount} is back in ${p.name || 'the user'}'s balance`)
        // A failed payout puts the user back in the pending list.
        if (action === 'failed') onChanged?.()
      }
    } finally {
      setBusy(null)
    }
  }

  if (loadFailed) {
    return (
      <div role="alert" style={{ display: 'flex', alignItems: 'center', gap: '12px', marginTop: '28px', fontFamily: FONT, fontSize: '14px', color: 'var(--error)' }}>
        Couldn't load the Sending list.
        <button onClick={() => load()} style={{ fontSize: '13px', padding: '6px 12px', minHeight: '32px', borderRadius: '6px', border: '1px solid var(--brand)', backgroundColor: 'var(--surface)', cursor: 'pointer', fontFamily: FONT, color: 'var(--brand)', fontWeight: 600 }}>Retry</button>
      </div>
    )
  }
  if (payouts.length === 0) return null
  const btn = (color: string): React.CSSProperties => ({
    fontSize: '13px', padding: '6px 12px', minHeight: '32px', borderRadius: '6px', border: `1px solid ${color}`,
    backgroundColor: 'var(--surface)', cursor: 'pointer', fontFamily: FONT, color, fontWeight: 600, flexShrink: 0,
  })
  const caption: React.CSSProperties = { fontFamily: FONT, fontSize: '13px', color: 'var(--text-secondary)' }
  const row: React.CSSProperties = { display: 'flex', gap: '8px', alignItems: 'center' }
  const field: React.CSSProperties = { ...inputStyle, flex: 1, minWidth: 0, margin: 0 }
  return (
    <>
      <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: 'var(--text)', marginTop: '28px', marginBottom: '12px' }}>Sending</div>
      {payouts.map(p => (
        <div key={p.id} style={{ padding: '12px 0', borderBottom: '1px solid var(--border)' }}>
          <div style={{ fontFamily: FONT, fontSize: '14px', color: 'var(--text)', fontWeight: 500 }}>
            {p.name || 'No name'} · ${(p.amount_cents / 100).toFixed(2)} to @{p.venmo_username}
          </div>
          <div style={{ ...caption, marginBottom: '8px' }}>
            Payout #{p.id} · {p.rebate_count} rebate{p.rebate_count !== 1 ? 's' : ''} · {p.email || 'No contact'}
          </div>
          {p.claim === 'other' && <div style={caption}>Another admin is sending this payout.</div>}
          {(p.claim === '' || p.claim === 'mine_expired') && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
              <div style={caption}>{p.claim === 'mine_expired' ? 'Your claim expired. Claim it again before you record anything.' : 'Claim it before you send anything in Venmo.'}</div>
              <button disabled={busy === p.id} onClick={() => run(p, 'claim')} style={{ ...btn('var(--brand)'), alignSelf: 'flex-start' }}>I'm sending this</button>
            </div>
          )}
          {p.claim === 'other_expired' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
              <div style={caption}>Another admin's claim expired. Check Venmo before you take it over.</div>
              <div style={row}>
                <select aria-label={`Confirm payout ${p.id} was not sent`} value={takeovers[p.id] || ''}
                  onChange={e => setTakeovers(prev => ({ ...prev, [p.id]: e.target.value }))} style={field}>
                  <option value="">Was it sent?</option>
                  {TAKEOVER.map(r => <option key={r.value} value={r.value}>{r.label}</option>)}
                </select>
                <button disabled={busy === p.id} onClick={() => run(p, 'claim')} style={btn('var(--brand)')}>Take over</button>
              </div>
            </div>
          )}
          {p.claim === 'mine' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
              <div style={caption}>You are sending this. Send ${(p.amount_cents / 100).toFixed(2)} to @{p.venmo_username} in Venmo, then record it.</div>
              <div style={row}>
                <input
                  aria-label={`Venmo transaction id for payout ${p.id}`}
                  placeholder="Venmo transaction id"
                  inputMode="numeric"
                  value={refs[p.id] || ''}
                  onChange={e => setRefs(prev => ({ ...prev, [p.id]: e.target.value }))}
                  style={field}
                />
                <button disabled={busy === p.id} onClick={() => run(p, 'sent')} style={btn('var(--brand)')}>Mark sent</button>
              </div>
              <div style={row}>
                <select aria-label={`Why payout ${p.id} failed`} value={reasons[p.id] || ''}
                  onChange={e => setReasons(prev => ({ ...prev, [p.id]: e.target.value }))} style={field}>
                  <option value="">Why did it fail?</option>
                  {REASONS.map(r => <option key={r.value} value={r.value}>{r.label}</option>)}
                </select>
                <button disabled={busy === p.id} onClick={() => run(p, 'failed')} style={btn('var(--error)')}>Mark failed</button>
              </div>
            </div>
          )}
        </div>
      ))}
    </>
  )
}
