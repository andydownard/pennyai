// The Household nudges switch in Penny's settings (FIX_LIST build requirement
// 8). What it pins down: the row shows only where the browser can take push
// and the server has nudges on; it starts off and asks the browser nothing
// until it is turned on; turning it on subscribes with the server's key and
// registers this device; turning it off removes it; blocked notifications
// show how to turn them on; a failed save toasts; a double tap sends once.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { HouseholdNudges, keyBytes } from './HouseholdNudges'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
import { fetchAPI, fetchAction } from '../api'

// A real P-256 public key in base64url, the form the server hands out.
const KEY = 'BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U'
const OLD_KEY = 'BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM'
const ENDPOINT = 'https://fcm.googleapis.com/fcm/send/this-phone'
const BLOCKED = 'Turn on notifications for Groflo in your phone settings.'
const ABOUT = 'Get a note when someone in your household starts shopping or adds items. Nothing else.'

interface StubSub {
  endpoint: string
  options: { applicationServerKey: ArrayBuffer | null }
  toJSON: () => unknown
  unsubscribe: ReturnType<typeof vi.fn>
}

function stubSub(key: string): StubSub {
  return {
    endpoint: ENDPOINT,
    options: { applicationServerKey: keyBytes(key).buffer as ArrayBuffer },
    toJSON: () => ({ endpoint: ENDPOINT, expirationTime: null, keys: { p256dh: 'p', auth: 'a' } }),
    unsubscribe: vi.fn(() => Promise.resolve(true)),
  }
}

/** Stands in for a browser with web push: a service worker, its PushManager and Notification. */
function stubBrowser(opts: { permission?: NotificationPermission; answer?: NotificationPermission; existing?: StubSub | null } = {}) {
  const fresh = stubSub(KEY)
  const pushManager = {
    getSubscription: vi.fn(() => Promise.resolve(opts.existing ?? null)),
    subscribe: vi.fn((_o: { userVisibleOnly: boolean; applicationServerKey: Uint8Array }) => Promise.resolve(fresh)),
  }
  const N = {
    permission: opts.permission ?? 'default',
    requestPermission: vi.fn(() => {
      N.permission = opts.answer ?? 'granted'
      return Promise.resolve(N.permission)
    }),
  }
  Object.defineProperty(navigator, 'serviceWorker', {
    configurable: true,
    value: { getRegistration: vi.fn(() => Promise.resolve({ pushManager })) },
  })
  Object.assign(window, { PushManager: function PushManager() {}, Notification: N })
  return { pushManager, N, fresh }
}

const switchEl = () => screen.getByRole('switch', { name: 'Household nudges' })

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchAPI).mockResolvedValue({ public_key: KEY, on: false })
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
})

afterEach(() => {
  Reflect.deleteProperty(navigator, 'serviceWorker')
  Reflect.deleteProperty(window, 'PushManager')
  Reflect.deleteProperty(window, 'Notification')
})

describe('keyBytes', () => {
  it('turns the base64url public key into its 65 bytes', () => {
    const bytes = keyBytes(KEY)
    expect(bytes).toHaveLength(65)
    expect(bytes[0]).toBe(4)
    expect(Array.from(bytes)).toEqual(Array.from(Buffer.from(KEY, 'base64url')))
  })
})

describe('HouseholdNudges', () => {
  it('is not shown where the browser has no web push', () => {
    render(<HouseholdNudges />)
    expect(screen.queryByText('Household nudges')).toBeNull()
    expect(fetchAPI).not.toHaveBeenCalled()
  })

  it('is not shown when the server has nudges off', async () => {
    stubBrowser()
    vi.mocked(fetchAPI).mockResolvedValue(null)
    render(<HouseholdNudges />)
    await waitFor(() => expect(screen.queryByText('Household nudges')).toBeNull())
  })

  it('starts off and asks the browser nothing until it is turned on', async () => {
    const { N } = stubBrowser()
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalledWith('/api/household/nudges'))
    expect(switchEl().getAttribute('aria-checked')).toBe('false')
    expect(screen.getByText(ABOUT)).toBeTruthy()
    expect(N.requestPermission).not.toHaveBeenCalled()
  })

  it("asks the server about this device's subscription", async () => {
    stubBrowser({ permission: 'granted', existing: stubSub(KEY) })
    vi.mocked(fetchAPI).mockResolvedValue({ public_key: KEY, on: true })
    render(<HouseholdNudges />)
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    expect(fetchAPI).toHaveBeenCalledWith(`/api/household/nudges?endpoint=${encodeURIComponent(ENDPOINT)}`)
  })

  it("turning it on asks permission, subscribes with the server's key and registers this device", async () => {
    const { N, pushManager, fresh } = stubBrowser()
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    expect(N.requestPermission).toHaveBeenCalledTimes(1)
    expect(pushManager.subscribe).toHaveBeenCalledTimes(1)
    const opts = pushManager.subscribe.mock.calls[0][0]
    expect(opts.userVisibleOnly).toBe(true)
    expect(Array.from(opts.applicationServerKey)).toEqual(Array.from(keyBytes(KEY)))
    expect(fetchAction).toHaveBeenCalledTimes(1)
    const [url, init] = vi.mocked(fetchAction).mock.calls[0]
    expect(url).toBe('/api/household/nudges')
    expect(init?.method).toBe('PUT')
    expect(JSON.parse(init?.body as string)).toEqual(fresh.toJSON())
  })

  it('a subscription made with an old key is replaced', async () => {
    const old = stubSub(OLD_KEY)
    const { pushManager } = stubBrowser({ permission: 'granted', existing: old })
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    expect(old.unsubscribe).toHaveBeenCalledTimes(1)
    expect(pushManager.subscribe).toHaveBeenCalledTimes(1)
  })

  it('shows how to turn notifications on when they are blocked', async () => {
    stubBrowser({ permission: 'denied' })
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    expect(screen.getByText(BLOCKED)).toBeTruthy()
    expect(switchEl().getAttribute('aria-checked')).toBe('false')
  })

  it('a "no" from the browser shows how to turn them on and registers nothing', async () => {
    const { pushManager } = stubBrowser({ answer: 'denied' })
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    await waitFor(() => expect(screen.getByText(BLOCKED)).toBeTruthy())
    expect(pushManager.subscribe).not.toHaveBeenCalled()
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('a dismissed prompt leaves it off and registers nothing', async () => {
    stubBrowser({ answer: 'default' })
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    await waitFor(() => expect(screen.getByText(ABOUT)).toBeTruthy())
    expect(switchEl().getAttribute('aria-checked')).toBe('false')
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('turning it off removes this device and its subscription', async () => {
    const sub = stubSub(KEY)
    stubBrowser({ permission: 'granted', existing: sub })
    vi.mocked(fetchAPI).mockResolvedValue({ public_key: KEY, on: true })
    render(<HouseholdNudges />)
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    fireEvent.click(switchEl())
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('false'))
    const [url, init] = vi.mocked(fetchAction).mock.calls[0]
    expect(url).toBe('/api/household/nudges')
    expect(init?.method).toBe('DELETE')
    expect(JSON.parse(init?.body as string)).toEqual({ endpoint: ENDPOINT })
    expect(sub.unsubscribe).toHaveBeenCalledTimes(1)
  })

  it('a failed save says so and stays off', async () => {
    stubBrowser()
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500 })
    const showToast = vi.fn()
    render(<HouseholdNudges showToast={showToast} />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    await waitFor(() => expect(showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(switchEl().getAttribute('aria-checked')).toBe('false')
  })

  it('a double tap sends one request', async () => {
    stubBrowser()
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(switchEl())
    fireEvent.click(switchEl())
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    expect(fetchAction).toHaveBeenCalledTimes(1)
  })

  it('the whole row is a tap target', async () => {
    stubBrowser()
    render(<HouseholdNudges />)
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(screen.getByText(ABOUT))
    await waitFor(() => expect(switchEl().getAttribute('aria-checked')).toBe('true'))
    expect(fetchAction).toHaveBeenCalledTimes(1)
  })
})
