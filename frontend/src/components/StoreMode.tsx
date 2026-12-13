// =============================================================================
// Store Mode: the list as the shopper walks the store (replaces Trip Planner).
//
// Sorted in the department order Penny learned for this store
// (GET /api/list/department-order). 56px rows; a tap anywhere checks an item
// off, and a checked row stays where it is, dimmed. A quiet line reports the
// offline queue ("Offline. N changes waiting to sync." / "All changes
// synced."). The screen stays awake while this page is open. One "Done
// shopping" button leads to the receipt flow.
// =============================================================================
import { useEffect, useState } from 'react'
import { fetchAPI, fetchAction } from '../api'
import { PageIcon } from './PageIcon'
import { FONT, FONT_2XS, FONT_BASE, FONT_LG, FONT_SM, DEPARTMENTS, buttons } from '../styles'
import { syncStatusText } from '../offlineQueue'
import { PennyAvatar } from './PennyAvatar'
import type { ListItem } from './ItemRow'

export interface StoreModeProps {
  items: ListItem[]
  storeName: string | null
  onToggle: (id: number) => void
  onBack: () => void
  onDone: () => void
  // Called once on open, so the list is fresh (and loaded after a reload on /store).
  onOpen?: () => void
  pendingCount: number
  syncWaiting: boolean
  justSynced: boolean
  isOffline: boolean
}

/** Screens that keep the list live: the stream, the reconnect refresh and the return-to-tab refresh. */
export function listLiveScreen(screen: string): boolean {
  return screen === 'home' || screen === 'store'
}

/** The departments on the list in walking order: learned first, else the usual layout; others A to Z. */
export function storeOrder(items: Pick<ListItem, 'department'>[], learned: string[] | null): string[] {
  const base = learned && learned.length > 0 ? learned : DEPARTMENTS
  const onList = new Set(items.map(i => i.department))
  const order = base.filter(d => onList.has(d))
  const rest = [...onList].filter(d => !base.includes(d)).sort((a, b) => a.localeCompare(b))
  return [...order, ...rest]
}

// Keep the screen on while Store Mode is open. The browser lets go of the lock when the tab is
// hidden, so ask again when it comes back. Where the browser has no Wake Lock, nothing happens.
function useScreenWakeLock() {
  useEffect(() => {
    const wl = (navigator as Navigator & { wakeLock?: { request: (t: 'screen') => Promise<{ release: () => Promise<void> }> } }).wakeLock
    if (!wl) return
    let closed = false
    const held: { release: () => Promise<void> }[] = []
    const acquire = () => {
      wl.request('screen').then(lock => {
        if (closed) { lock.release().catch(() => {}); return }
        held.push(lock)
      }).catch(() => { /* not allowed now (battery saver, hidden tab): nothing to do */ })
    }
    const onVisible = () => { if (document.visibilityState === 'visible') acquire() }
    acquire()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      closed = true
      document.removeEventListener('visibilitychange', onVisible)
      for (const lock of held) lock.release().catch(() => {})
    }
  }, [])
}

const CheckIcon = ({ size = 16, width = 3 }: { size?: number; width?: number }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={width} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12" /></svg>
)

export function StoreMode({ items, storeName, onToggle, onBack, onDone, onOpen, pendingCount, syncWaiting, justSynced, isOffline }: StoreModeProps) {
  const [learned, setLearned] = useState<string[] | null>(null)
  useScreenWakeLock()

  useEffect(() => {
    onOpen?.()
    let live = true
    fetchAPI(`/api/list/department-order?store=${encodeURIComponent(storeName ?? '')}`)
      .then(data => {
        if (!live || !data || Array.isArray(data)) return
        if (data.learned && Array.isArray(data.departments)) setLearned(data.departments as string[])
      })
      .catch(() => { /* the usual layout stands */ })
    return () => { live = false }
  }, [storeName]) // eslint-disable-line react-hooks/exhaustive-deps

  // Tell the household the shopper is at the store (the opt-in household nudge, PR 172).
  // Once per open; the server decides who is nudged and dedupes. Errors change nothing here.
  useEffect(() => {
    fetchAction('/api/household/at-store', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    }).catch(() => {})
  }, [])

  // Record the store the household is shopping at, so the trip is saved with it.
  // Fire-and-forget: Store Mode works the same if this fails.
  useEffect(() => {
    if (!storeName) return
    fetchAction('/api/household/store', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ store_name: storeName }),
    }).catch(() => {})
  }, [storeName])

  const depts = storeOrder(items, learned)
  const remaining = items.filter(i => !i.checked).length
  const empty = items.length === 0
  const allDone = !empty && remaining === 0
  const status = syncStatusText({ waiting: syncWaiting || isOffline, justSynced, count: pendingCount })
  const pennyLine = allDone ? "That's everything." : `${remaining} ${remaining === 1 ? 'item' : 'items'} left.`

  return (
    <div style={{ height: '100dvh', display: 'flex', flexDirection: 'column', backgroundColor: 'var(--bg)', fontFamily: FONT }}>
      <header style={{ flexShrink: 0, display: 'flex', alignItems: 'center', padding: '4px 8px', backgroundColor: 'var(--surface)', borderBottom: '1px solid var(--border)' }}>
        <button onClick={onBack} aria-label="Back to list" style={{ ...buttons.icon, color: 'var(--text)' }}>
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><polyline points="15 18 9 12 15 6" /></svg>
        </button>
        <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', minWidth: 0 }}>
          <h1 style={{ margin: 0, display: 'flex', alignItems: 'center', gap: '6px', fontSize: FONT_LG, fontWeight: 700, color: 'var(--text)' }}>
            <PageIcon name="store" size={20} />At the store
          </h1>
          {storeName && <span style={{ fontSize: FONT_2XS, color: 'var(--text-secondary)' }}>{storeName}</span>}
        </div>
        <span style={{ width: '44px', flexShrink: 0 }} />
      </header>

      <main style={{ flex: 1, overflowY: 'auto', overscrollBehavior: 'none' }} aria-label="Shopping list in store order">
        {status && (
          <div style={{ display: 'flex', justifyContent: 'center', padding: '8px 16px 0' }}>
            <span role="status" aria-live="polite" style={{
              display: 'inline-flex', alignItems: 'center', gap: '6px', padding: '6px 14px', borderRadius: '999px',
              fontSize: FONT_SM, fontWeight: 600, whiteSpace: 'nowrap',
              ...(justSynced && !syncWaiting
                ? { backgroundColor: 'var(--success-bg)', color: 'var(--success)', border: '1px solid color-mix(in srgb, var(--success) 25%, transparent)' }
                : { backgroundColor: 'var(--surface)', color: 'var(--text-secondary)', border: '1px solid var(--border)' }),
            }}>{status}</span>
          </div>
        )}

        {empty && (
          <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', textAlign: 'center', padding: '96px 24px 0', gap: '8px' }}>
            <PennyAvatar size={56} />
            <h2 style={{ margin: '8px 0 0', fontSize: FONT_LG, color: 'var(--text)' }}>Your list is empty</h2>
            <p style={{ margin: 0, maxWidth: '280px', fontSize: FONT_BASE, color: 'var(--text-secondary)' }}>Add what you need on your list first. Penny sorts it by aisle for this store.</p>
            <button onClick={onBack} style={{ ...buttons.primary, width: 'auto', padding: '12px 24px', marginTop: '12px', borderRadius: '12px' }}>Go to my list</button>
          </div>
        )}

        {allDone && (
          <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', padding: '40px 24px 8px', gap: '8px' }}>
            <span style={{ width: '48px', height: '48px', borderRadius: '50%', backgroundColor: 'var(--brand-tint)', color: 'var(--brand)', display: 'flex', alignItems: 'center', justifyContent: 'center' }}><CheckIcon size={24} width={2} /></span>
            <h2 style={{ margin: 0, fontSize: FONT_LG, color: 'var(--text)' }}>Everything is checked off</h2>
          </div>
        )}

        {depts.map(dept => {
          const rows = items.filter(i => i.department === dept).sort((a, b) => a.name.localeCompare(b.name))
          const left = rows.filter(i => !i.checked).length
          return (
            <section key={dept} aria-label={dept}>
              <h3 style={{ display: 'flex', justifyContent: 'space-between', margin: 0, padding: '14px 16px 6px', fontSize: FONT_2XS, fontWeight: 600, letterSpacing: '0.6px', textTransform: 'uppercase', color: 'var(--text-secondary)' }}>
                <span>{dept}</span>{left > 0 && <span>{left}</span>}
              </h3>
              {rows.map(item => {
                const label = item.brand && !item.name.toLowerCase().includes(item.brand.toLowerCase()) ? `${item.brand} ${item.name}` : item.name
                const meta = [item.quantity > 1 ? String(item.quantity) : '', item.size].filter(Boolean).join(' · ')
                return (
                  <button
                    key={item.id}
                    data-name={label}
                    aria-pressed={item.checked}
                    onClick={() => onToggle(item.id)}
                    style={{
                      ...buttons.reset, display: 'flex', alignItems: 'center', gap: '12px', width: '100%', minHeight: '56px',
                      padding: '6px 0 6px 16px', textAlign: 'left', fontFamily: FONT,
                      backgroundColor: item.checked ? 'var(--bg)' : 'var(--surface)', borderBottom: '1px solid var(--border)',
                    }}
                  >
                    {item.emoji && <span aria-hidden="true" style={{ fontSize: '1.25rem', width: '28px', textAlign: 'center', opacity: item.checked ? 0.45 : 1 }}>{item.emoji}</span>}
                    <span style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: '1px' }}>
                      <span style={{
                        fontSize: FONT_BASE, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis',
                        color: item.checked ? 'var(--text-secondary)' : 'var(--text)', textDecoration: item.checked ? 'line-through' : 'none',
                      }}>{label}</span>
                      {meta && <span style={{ fontSize: FONT_2XS, color: 'var(--text-secondary)', opacity: item.checked ? 0.7 : 1 }}>{meta}</span>}
                      {item.sponsored_brand && <span style={{ fontSize: FONT_2XS, color: 'var(--text-secondary)', opacity: item.checked ? 0.7 : 1 }}>Sponsored · {item.sponsored_brand}</span>}
                    </span>
                    <span style={{ width: '56px', alignSelf: 'stretch', display: 'flex', alignItems: 'center', justifyContent: 'center', flexShrink: 0 }}>
                      <span style={{
                        width: '28px', height: '28px', borderRadius: '50%', display: 'flex', alignItems: 'center', justifyContent: 'center',
                        color: 'var(--on-brand)', boxSizing: 'border-box',
                        border: `2px solid ${item.checked ? 'var(--brand)' : 'var(--checkbox-border)'}`,
                        backgroundColor: item.checked ? 'var(--brand)' : 'transparent',
                      }}>{item.checked && <CheckIcon />}</span>
                    </span>
                  </button>
                )
              })}
            </section>
          )
        })}
        <div style={{ height: '16px' }} />
      </main>

      {!empty && (
        <footer style={{ flexShrink: 0, backgroundColor: 'var(--surface)', borderTop: '1px solid var(--border)' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '10px', padding: '8px 16px', backgroundColor: 'var(--penny-bg)' }}>
            <PennyAvatar size={32} />
            <span style={{ fontSize: FONT_BASE, color: 'var(--text)' }}>{pennyLine}</span>
          </div>
          <div style={{ padding: '12px 16px calc(20px + env(safe-area-inset-bottom, 0px))' }}>
            <button
              onClick={onDone}
              style={allDone
                ? { ...buttons.primary, borderRadius: '12px' }
                : { ...buttons.primary, borderRadius: '12px', backgroundColor: 'var(--surface)', color: 'var(--brand)', border: '1.5px solid var(--brand)' }}
            >Done shopping</button>
          </div>
        </footer>
      )}
    </div>
  )
}
