// =============================================================================
// Household nudges (FIX_LIST build requirement 8): the one switch for web push,
// household only, off by default. The server sends two nudges only, "Someone in
// your household is at the store" and "Someone in your household added N
// items" (household_push.go). The browser is asked for permission only when the
// switch is turned on. The server holds the state: this device is on when the
// server has its subscription (GET /api/household/nudges?device=, a hash of the
// endpoint) and the subscription was made with the server's current key.
//
// The row shows once the server answers that nudges are on. It is not shown
// where the browser has no web push (Safari on iPhone outside a Home Screen
// app, for one), before the service worker is active, or while the server has
// nudges off, so it never appears and then vanishes.
// =============================================================================
import { useEffect, useRef, useState } from 'react'
import { ToggleSwitch } from './ToggleSwitch'
import { fetchAPI, fetchAction } from '../api'
import { FONT, FONT_SM, FONT_XS, pageStyles } from '../styles'
import { deviceHash, keyBytes, pushSupported, sameKey } from '../householdPush'

type NudgeState = 'hidden' | 'off' | 'on' | 'blocked'

const API = '/api/household/nudges'
const JSON_HEADERS = { 'Content-Type': 'application/json' }

export function HouseholdNudges({ showToast }: { showToast?: (msg: string, type?: 'success' | 'error') => void }) {
  const [state, setState] = useState<NudgeState>('hidden')
  const publicKey = useRef('')
  const busy = useRef(false)

  useEffect(() => {
    if (!pushSupported()) return
    let live = true
    ;(async () => {
      // Waits for an active service worker (there is none in development).
      const reg = await navigator.serviceWorker.ready
      const sub = await reg.pushManager.getSubscription()
      const status = await fetchAPI<{ public_key: string; on: boolean }>(
        sub ? `${API}?device=${await deviceHash(sub.endpoint)}` : API)
      if (!live || !status) return
      publicKey.current = status.public_key
      // A subscription made with an older key gets no nudges: show off, and the next tap replaces it.
      const on = status.on && sameKey(sub?.options.applicationServerKey, keyBytes(status.public_key))
      setState(Notification.permission === 'denied' ? 'blocked' : on ? 'on' : 'off')
    })().catch(() => { /* the row stays hidden */ })
    return () => { live = false }
  }, [])

  const failed = () => showToast?.('Something went wrong. Try again.', 'error')

  // Permission is asked first, in the tap itself: browsers ask only from a tap.
  const turnOn = async () => {
    const permission = await Notification.requestPermission()
    if (permission === 'denied') { setState('blocked'); return }
    if (permission !== 'granted') return
    const reg = await navigator.serviceWorker.ready
    const key = keyBytes(publicKey.current)
    const subscribe = () => reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key })
    const register = (sub: PushSubscription) =>
      fetchAction(API, { method: 'PUT', headers: JSON_HEADERS, body: JSON.stringify(sub.toJSON()) })
    let sub = await reg.pushManager.getSubscription()
    if (sub && !sameKey(sub.options.applicationServerKey, key)) { await sub.unsubscribe(); sub = null }
    if (!sub) sub = await subscribe()
    let res = await register(sub)
    if (res.status === 409) {
      // Another account holds this browser's subscription: start a fresh one.
      await sub.unsubscribe()
      res = await register(await subscribe())
    }
    if (res.ok) setState('on')
    else if (res.status !== 401) failed()
  }

  // The browser drops its subscription first, so this device is off even if
  // the server cannot be reached (the server then drops it on the next push).
  const turnOff = async () => {
    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.getSubscription()
    const dropped = sub ? await sub.unsubscribe().catch(() => false) : true
    const res = await fetchAction(API, { method: 'DELETE', headers: JSON_HEADERS, body: JSON.stringify({ endpoint: sub?.endpoint ?? '' }) })
    if (res.ok || dropped) setState('off')
    else if (res.status !== 401) failed()
  }

  // One change at a time: a second tap while one is running does nothing.
  const toggle = async () => {
    if (busy.current) return
    busy.current = true
    try {
      await (state === 'on' ? turnOff() : turnOn())
    } catch {
      failed()
    } finally {
      busy.current = false
    }
  }

  if (state === 'hidden') return null
  return (
    <div role="button" tabIndex={0} onClick={toggle} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle() } }} style={pageStyles.settingsCard}>
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9" /><path d="M13.73 21a2 2 0 0 1-3.46 0" />
      </svg>
      <div style={{ flex: 1 }}>
        <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)' }}>Household nudges</div>
        <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)', marginTop: '1px' }}>
          {state === 'blocked'
            ? 'Turn on notifications for Groflo in your phone settings.'
            : 'Get a note when someone in your household starts shopping or adds items. Nothing else.'}
        </div>
      </div>
      <ToggleSwitch value={state === 'on'} onChange={toggle} label="Household nudges" />
    </div>
  )
}
