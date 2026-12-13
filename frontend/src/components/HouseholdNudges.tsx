// =============================================================================
// Household nudges (FIX_LIST build requirement 8): the one switch for web push,
// household only, off by default. The server sends two nudges only, "Someone in
// your household is at the store" and "Someone in your household added N
// items" (household_push.go). The browser is asked for permission only when the
// switch is turned on. The server holds the state: this device is on when the
// server has its subscription (GET /api/household/nudges?endpoint=).
//
// The row is not shown where the browser has no web push (Safari on iPhone
// outside a Home Screen app, for one) or when the server has nudges off.
// =============================================================================
import { useEffect, useRef, useState } from 'react'
import { ToggleSwitch } from './ToggleSwitch'
import { fetchAPI, fetchAction } from '../api'
import { FONT, FONT_SM, FONT_XS, pageStyles } from '../styles'

type NudgeState = 'hidden' | 'off' | 'on' | 'blocked'

const API = '/api/household/nudges'
const JSON_HEADERS = { 'Content-Type': 'application/json' }

function pushSupported(): boolean {
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window
}

/** The server's VAPID public key (base64url) as the bytes PushManager.subscribe takes. */
export function keyBytes(base64url: string): Uint8Array<ArrayBuffer> {
  const b64 = base64url.replace(/-/g, '+').replace(/_/g, '/')
  return Uint8Array.from(atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4)), c => c.charCodeAt(0))
}

function sameKey(a: ArrayBuffer | null | undefined, b: Uint8Array): boolean {
  const x = a ? new Uint8Array(a) : new Uint8Array()
  return x.length === b.length && x.every((v, i) => v === b[i])
}

/** This browser's service worker registration and its push subscription, if any. */
async function thisDevice() {
  const reg = await navigator.serviceWorker.getRegistration()
  return reg ? { reg, sub: await reg.pushManager.getSubscription() } : null
}

export function HouseholdNudges({ showToast }: { showToast?: (msg: string, type?: 'success' | 'error') => void }) {
  const [state, setState] = useState<NudgeState>(() =>
    !pushSupported() ? 'hidden' : Notification.permission === 'denied' ? 'blocked' : 'off')
  const publicKey = useRef('')
  const busy = useRef(false)

  useEffect(() => {
    if (!pushSupported()) return
    let live = true
    thisDevice().catch(() => null).then(async device => {
      const endpoint = device?.sub?.endpoint
      const status = device && await fetchAPI<{ public_key: string; on: boolean }>(
        endpoint ? `${API}?endpoint=${encodeURIComponent(endpoint)}` : API)
      if (!live) return
      if (!status) { setState('hidden'); return }
      publicKey.current = status.public_key
      setState(Notification.permission === 'denied' ? 'blocked' : status.on ? 'on' : 'off')
    })
    return () => { live = false }
  }, [])

  const failed = () => showToast?.('Something went wrong. Try again.', 'error')

  // Permission is asked first, in the tap itself: browsers ask only from a tap.
  const turnOn = async () => {
    const permission = await Notification.requestPermission()
    if (permission === 'denied') { setState('blocked'); return }
    if (permission !== 'granted') return
    const device = await thisDevice()
    if (!device) { failed(); return }
    const key = keyBytes(publicKey.current)
    let sub = device.sub
    if (sub && !sameKey(sub.options.applicationServerKey, key)) { await sub.unsubscribe(); sub = null }
    sub = sub ?? await device.reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key })
    const res = await fetchAction(API, { method: 'PUT', headers: JSON_HEADERS, body: JSON.stringify(sub.toJSON()) })
    if (res.ok) setState('on')
    else if (res.status !== 401) failed()
  }

  const turnOff = async () => {
    const device = await thisDevice()
    const res = await fetchAction(API, { method: 'DELETE', headers: JSON_HEADERS, body: JSON.stringify({ endpoint: device?.sub?.endpoint ?? '' }) })
    if (!res.ok) { if (res.status !== 401) failed(); return }
    setState('off')
    await device?.sub?.unsubscribe().catch(() => false)
  }

  // One change at a time: a second tap (or the switch's click reaching the row)
  // while one is running does nothing.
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
