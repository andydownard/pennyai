// The durable offline check-off queue (FIX_LIST row 29, Build requirement 7).
import { describe, it, expect, afterEach, vi } from 'vitest'
import {
  memoryOpStore, opStore, setOpStore, clearOfflineQueue, newOpId, overlayOps, queueScope, syncStatusText,
  type CheckOp,
} from './offlineQueue'

const op = (over: Partial<CheckOp> = {}): CheckOp => ({ opId: 'a', scope: 'u1:7', userId: 'u1', householdId: 7, itemId: 1, checked: true, queuedAt: 1, ...over })

afterEach(() => { setOpStore(null); vi.unstubAllGlobals() })

describe('memoryOpStore', () => {
  it('puts, lists, replaces by op id, removes and clears', async () => {
    const s = memoryOpStore()
    await s.put(op({ opId: 'a' }))
    await s.put(op({ opId: 'b', itemId: 2 }))
    await s.put(op({ opId: 'a', checked: false }))
    expect((await s.all()).map(o => [o.opId, o.checked])).toEqual([['a', false], ['b', true]])
    await s.remove('a')
    expect((await s.all()).map(o => o.opId)).toEqual(['b'])
    await s.clear()
    expect(await s.all()).toEqual([])
  })

  it('replace swaps one op for another in one step', async () => {
    const s = memoryOpStore()
    await s.put(op({ opId: 'a' }))
    await s.replace('a', op({ opId: 'b', checked: false }))
    expect((await s.all()).map(o => [o.opId, o.checked])).toEqual([['b', false]])
  })

  it('stores copies, so a caller changing its object does not change the stored op', async () => {
    const s = memoryOpStore()
    const o = op()
    await s.put(o)
    o.checked = false
    expect((await s.all())[0].checked).toBe(true)
  })
})

describe('opStore', () => {
  it('falls back to memory when the browser has no IndexedDB', async () => {
    vi.stubGlobal('indexedDB', undefined)
    setOpStore(null)
    const s = opStore()
    await s.put(op())
    expect(await s.all()).toHaveLength(1)
  })

  it('clearOfflineQueue empties the store (sign-out, household change)', async () => {
    const s = memoryOpStore()
    setOpStore(s)
    await s.put(op())
    await clearOfflineQueue()
    expect(await s.all()).toEqual([])
  })
})

describe('queueScope', () => {
  it('is account and household; until both are confirmed there is no scope', () => {
    expect(queueScope('u1', 7)).toBe('u1:7')
    expect(queueScope('u1', null)).toBe('')
    expect(queueScope('u1', undefined)).toBe('')
    expect(queueScope(null, 7)).toBe('')
  })
})

describe('newOpId', () => {
  it('is unique and short enough for the server (64 characters at most)', () => {
    const ids = new Set(Array.from({ length: 50 }, () => newOpId()))
    expect(ids.size).toBe(50)
    for (const id of ids) expect(id.length).toBeLessThanOrEqual(64)
  })
})

describe('overlayOps', () => {
  it('shows the newest wanted state of each queued item over the server list', () => {
    const items = [{ id: 1, checked: false }, { id: 2, checked: true }, { id: 3, checked: false }]
    const ops = [op({ opId: 'a', itemId: 1, checked: true }), op({ opId: 'b', itemId: 2, checked: false }), op({ opId: 'c', itemId: 1, checked: false })]
    expect(overlayOps(items, ops)).toEqual([{ id: 1, checked: false }, { id: 2, checked: false }, { id: 3, checked: false }])
  })

  it('returns the same array when nothing is queued', () => {
    const items = [{ id: 1, checked: false }]
    expect(overlayOps(items, [])).toBe(items)
  })
})

describe('syncStatusText', () => {
  it('says how many changes wait while offline', () => {
    expect(syncStatusText({ waiting: true, justSynced: false, count: 3 })).toBe('Offline. 3 changes waiting to sync.')
    expect(syncStatusText({ waiting: true, justSynced: false, count: 1 })).toBe('Offline. 1 change waiting to sync.')
  })

  it('says all changes synced only after the server confirmed them', () => {
    expect(syncStatusText({ waiting: false, justSynced: true, count: 0 })).toBe('All changes synced.')
  })

  it('says nothing when online with nothing waiting', () => {
    expect(syncStatusText({ waiting: false, justSynced: false, count: 0 })).toBe('')
  })

  it('never uses an em dash', () => {
    for (const s of [syncStatusText({ waiting: true, justSynced: false, count: 0 }), syncStatusText({ waiting: true, justSynced: false, count: 2 })]) {
      expect(s).not.toContain('—')
    }
  })
})
