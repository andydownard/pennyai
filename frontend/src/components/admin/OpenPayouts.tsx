import { useState, useEffect } from 'react'
import { FONT } from '../../styles'
import { inputStyle } from './types'

// Payouts that are on their way. There is no Venmo API: the admin sends the
// money in Venmo, then records the Venmo transfer id here (Mark sent), which
// is what makes the shopper's rebates Paid. Mark failed returns the money to
// the shopper's Available balance; the server does each step once.

export interface OpenPayout {
  id: number
  user_id: string
  name: string
  email: string
  amount_cents: number
  venmo_username: string
  created_at: string
  rebate_count: number
}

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
  const [busy, setBusy] = useState<number | null>(null)

  useEffect(() => {
    fetch('/api/admin/payouts/open').then(r => (r.ok ? r.json() : [])).then(setPayouts).catch(() => {})
  }, [refreshKey])

  const act = async (p: OpenPayout, action: 'sent' | 'failed') => {
    if (busy !== null) return
    const ref = (refs[p.id] || '').trim()
    if (action === 'sent' && !ref) { showToast('Enter the Venmo transfer id first', 'error'); return }
    setBusy(p.id)
    try {
      const body = action === 'sent' ? { transfer_ref: ref } : { reason: '' }
      const res = await fetch(`/api/admin/payouts/${p.id}/${action}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
      if (res.ok) {
        setPayouts(prev => prev.filter(x => x.id !== p.id))
        showToast(action === 'sent'
          ? `Marked $${(p.amount_cents / 100).toFixed(2)} paid for ${p.name || 'user'}`
          : `Payout failed. $${(p.amount_cents / 100).toFixed(2)} is back in ${p.name || 'the user'}'s balance`)
      } else {
        showToast(await errorText(res, 'Failed to update payout'), 'error')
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
  return (
    <>
      <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: 'var(--text)', marginTop: '28px', marginBottom: '12px' }}>Sending</div>
      {payouts.map(p => (
        <div key={p.id} style={{ padding: '12px 0', borderBottom: '1px solid var(--border)' }}>
          <div style={{ fontFamily: FONT, fontSize: '14px', color: 'var(--text)', fontWeight: 500 }}>
            {p.name || 'No name'} · ${(p.amount_cents / 100).toFixed(2)} to {p.venmo_username ? `@${p.venmo_username}` : 'no Venmo username'}
          </div>
          <div style={{ fontFamily: FONT, fontSize: '12px', color: 'var(--text-secondary)', marginBottom: '8px' }}>
            Payout #{p.id} · {p.rebate_count} rebate{p.rebate_count !== 1 ? 's' : ''} · {p.email || 'No contact'}
          </div>
          <div style={{ display: 'flex', gap: '8px', alignItems: 'center' }}>
            <input
              aria-label={`Venmo transfer id for payout ${p.id}`}
              placeholder="Venmo transfer id"
              value={refs[p.id] || ''}
              onChange={e => setRefs(prev => ({ ...prev, [p.id]: e.target.value }))}
              style={{ ...inputStyle, flex: 1, minWidth: 0, margin: 0 }}
            />
            <button disabled={busy === p.id} onClick={() => act(p, 'sent')} style={btn('var(--brand)')}>Mark sent</button>
            <button disabled={busy === p.id} onClick={() => act(p, 'failed')} style={btn('var(--error)')}>Mark failed</button>
          </div>
        </div>
      ))}
    </>
  )
}
