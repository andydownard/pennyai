import { useState, useEffect } from 'react'
import { FONT } from '../../styles'
import { inputStyle } from './types'

// Payouts that are on their way. There is no Venmo API: an admin first
// claims a payout ("I'm sending this"), so no two admins send the same money,
// then sends it in Venmo and records the Venmo transaction id (Mark sent),
// which is what makes the shopper's rebates Paid. Mark failed returns the
// money to the shopper's Available balance. The server does each step once
// and refuses Mark sent or Mark failed while another admin's claim is active.

export interface OpenPayout {
  id: number
  user_id: string
  name: string
  email: string
  amount_cents: number
  venmo_username: string
  created_at: string
  rebate_count: number
  claimed_by_me: boolean
  claimed_by_other: boolean
}

// The fixed failure reasons the server accepts (no free text).
const REASONS: { value: string; label: string }[] = [
  { value: 'username_not_found', label: 'Venmo username not found' },
  { value: 'payment_declined', label: 'Payment declined' },
  { value: 'returned', label: 'Payment returned' },
  { value: 'other', label: 'Other' },
]

async function errorText(res: Response, fallback: string): Promise<string> {
  const body = await res.json().catch(() => null) as { error?: unknown } | null
  return typeof body?.error === 'string' && body.error ? body.error : fallback
}

export function OpenPayouts({ refreshKey, showToast }: {
  refreshKey: number
  showToast: (msg: string, type?: 'success' | 'error') => void
}) {
  const [payouts, setPayouts] = useState<OpenPayout[]>([])
  const [refs, setRefs] = useState<Record<number, string>>({})
  const [reasons, setReasons] = useState<Record<number, string>>({})
  const [busy, setBusy] = useState<number | null>(null)

  const load = () => fetch('/api/admin/payouts/open').then(r => (r.ok ? r.json() : [])).then(setPayouts).catch(() => {})
  useEffect(() => { load() }, [refreshKey])

  const post = (p: OpenPayout, action: string, body: object) =>
    fetch(`/api/admin/payouts/${p.id}/${action}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })

  const run = async (p: OpenPayout, action: 'claim' | 'sent' | 'failed') => {
    if (busy !== null) return
    const ref = (refs[p.id] || '').trim()
    const reason = reasons[p.id] || ''
    if (action === 'sent' && !ref) { showToast('Enter the Venmo transaction id first', 'error'); return }
    if (action === 'failed' && !reason) { showToast('Pick why it failed first', 'error'); return }
    setBusy(p.id)
    try {
      const res = await post(p, action, action === 'sent' ? { transfer_ref: ref } : action === 'failed' ? { reason } : {})
      if (!res.ok) {
        showToast(await errorText(res, 'Failed to update payout'), 'error')
        await load()
        return
      }
      const amount = `$${(p.amount_cents / 100).toFixed(2)}`
      if (action === 'claim') {
        setPayouts(prev => prev.map(x => (x.id === p.id ? { ...x, claimed_by_me: true, claimed_by_other: false } : x)))
        showToast(`You are sending ${amount} to @${p.venmo_username}. Record the Venmo transaction id when it goes through.`)
      } else {
        setPayouts(prev => prev.filter(x => x.id !== p.id))
        showToast(action === 'sent'
          ? `Marked ${amount} paid for ${p.name || 'user'}`
          : `Payout failed. ${amount} is back in ${p.name || 'the user'}'s balance`)
      }
    } finally {
      setBusy(null)
    }
  }

  if (payouts.length === 0) return null
  const btn = (color: string): React.CSSProperties => ({
    fontSize: '12px', padding: '6px 12px', minHeight: '32px', borderRadius: '6px', border: `1px solid ${color}`,
    backgroundColor: 'var(--surface)', cursor: 'pointer', fontFamily: FONT, color, fontWeight: 600, flexShrink: 0,
  })
  const caption: React.CSSProperties = { fontFamily: FONT, fontSize: '12px', color: 'var(--text-secondary)' }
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
          {p.claimed_by_other ? (
            <div style={caption}>Another admin is sending this payout.</div>
          ) : !p.claimed_by_me ? (
            <button disabled={busy === p.id} onClick={() => run(p, 'claim')} style={btn('var(--brand)')}>I'm sending this</button>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
              <div style={{ display: 'flex', gap: '8px', alignItems: 'center' }}>
                <input
                  aria-label={`Venmo transaction id for payout ${p.id}`}
                  placeholder="Venmo transaction id"
                  inputMode="numeric"
                  value={refs[p.id] || ''}
                  onChange={e => setRefs(prev => ({ ...prev, [p.id]: e.target.value }))}
                  style={{ ...inputStyle, flex: 1, minWidth: 0, margin: 0 }}
                />
                <button disabled={busy === p.id} onClick={() => run(p, 'sent')} style={btn('var(--brand)')}>Mark sent</button>
              </div>
              <div style={{ display: 'flex', gap: '8px', alignItems: 'center' }}>
                <select
                  aria-label={`Why payout ${p.id} failed`}
                  value={reasons[p.id] || ''}
                  onChange={e => setReasons(prev => ({ ...prev, [p.id]: e.target.value }))}
                  style={{ ...inputStyle, flex: 1, minWidth: 0, margin: 0 }}
                >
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
