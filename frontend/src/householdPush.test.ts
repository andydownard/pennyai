// Web push helpers shared by the Household nudges switch and sign-out.

import { describe, it, expect, vi, afterEach } from 'vitest'
import { createHash } from 'node:crypto'
import { deviceHash, forgetThisDevice, keyBytes, sameKey, thisDeviceEndpoint } from './householdPush'

const KEY = 'BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U'

afterEach(() => {
  Reflect.deleteProperty(navigator, 'serviceWorker')
  Reflect.deleteProperty(window, 'PushManager')
  Reflect.deleteProperty(window, 'Notification')
})

describe('keyBytes and sameKey', () => {
  it('turns the base64url public key into its 65 bytes', () => {
    const bytes = keyBytes(KEY)
    expect(bytes).toHaveLength(65)
    expect(bytes[0]).toBe(4)
    expect(Array.from(bytes)).toEqual(Array.from(Buffer.from(KEY, 'base64url')))
  })

  it('tells a subscription made with this key from one made with another', () => {
    expect(sameKey(keyBytes(KEY).buffer as ArrayBuffer, keyBytes(KEY))).toBe(true)
    expect(sameKey(new Uint8Array(65).buffer, keyBytes(KEY))).toBe(false)
    expect(sameKey(null, keyBytes(KEY))).toBe(false)
  })
})

describe('deviceHash', () => {
  it('is the SHA-256 of the endpoint, hex, as the server computes it', async () => {
    const endpoint = 'https://fcm.googleapis.com/fcm/send/abc'
    expect(await deviceHash(endpoint)).toBe(createHash('sha256').update(endpoint).digest('hex'))
  })
})

describe('thisDeviceEndpoint (sign-out)', () => {
  it("is this browser's push endpoint, or empty when it has none", async () => {
    expect(await thisDeviceEndpoint()).toBe('')
    Object.defineProperty(navigator, 'serviceWorker', {
      configurable: true,
      value: { getRegistration: () => Promise.resolve({ pushManager: { getSubscription: () => Promise.resolve({ endpoint: 'https://fcm.googleapis.com/fcm/send/x' }) } }) },
    })
    Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'granted' } })
    expect(await thisDeviceEndpoint()).toBe('https://fcm.googleapis.com/fcm/send/x')
  })
})

describe('forgetThisDevice (sign-out)', () => {
  it("drops this browser's push subscription", async () => {
    const unsubscribe = vi.fn(() => Promise.resolve(true))
    Object.defineProperty(navigator, 'serviceWorker', {
      configurable: true,
      value: { getRegistration: () => Promise.resolve({ pushManager: { getSubscription: () => Promise.resolve({ unsubscribe }) } }) },
    })
    Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'granted' } })
    await forgetThisDevice()
    expect(unsubscribe).toHaveBeenCalledTimes(1)
  })

  it('does nothing, and never throws, where there is no push or no worker', async () => {
    await expect(forgetThisDevice()).resolves.toBeUndefined()
    Object.defineProperty(navigator, 'serviceWorker', {
      configurable: true,
      value: { getRegistration: () => Promise.reject(new Error('no worker')) },
    })
    Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'default' } })
    await expect(forgetThisDevice()).resolves.toBeUndefined()
  })
})
