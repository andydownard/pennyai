// The durable offline check-off queue's real store (FIX_LIST row 29, Build requirement 7).
// offlineQueue.test.ts covers the memory fallback. This file runs the IndexedDB store that
// production uses (on fake-indexeddb, since jsdom has no IndexedDB), because it is what makes
// "a reload in the store keeps the queue" true: what is saved is there on a new page, a swap is
// one transaction, a save that did not commit is reported as failed, a failed open is tried
// again, and sign-out is never stopped by storage that fails.
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { IDBFactory, IDBObjectStore as FakeObjectStore } from 'fake-indexeddb'
import { opStore, setOpStore, clearOfflineQueue, queueEpoch, type CheckOp } from './offlineQueue'

const op = (over: Partial<CheckOp> = {}): CheckOp => ({ opId: 'a', scope: 'u1:7', userId: 'u1', householdId: 7, itemId: 1, checked: true, version: 3, queuedAt: 1, ...over })

/** A new page: a fresh store (and connection) on the same database on the phone. */
const reload = () => { setOpStore(null); return opStore() }
// The store promises no order (the hook sorts by queuedAt), so tests compare by op id.
const byId = (ops: CheckOp[]) => [...ops].sort((x, y) => x.opId.localeCompare(y.opId))
const ids = (ops: CheckOp[]) => byId(ops).map(o => o.opId)

/** The phone cannot commit the next save (a full disk): the browser aborts the transaction after its requests ran. */
function failNextCommit() {
  const put = FakeObjectStore.prototype.put
  vi.spyOn(FakeObjectStore.prototype, 'put').mockImplementationOnce(function (this: IDBObjectStore, ...args: Parameters<IDBObjectStore['put']>) {
    const req = put.apply(this, args)
    req.addEventListener('success', () => this.transaction.abort())
    return req
  })
}

/** The browser refuses to open the database once, the way it reports it: an error event on the request. */
function failNextOpen(error: DOMException) {
  vi.spyOn(indexedDB, 'open').mockImplementationOnce(() => {
    const req = { error } as IDBOpenDBRequest
    queueMicrotask(() => req.onerror?.(new Event('error')))
    return req
  })
}

beforeEach(() => { vi.stubGlobal('indexedDB', new IDBFactory()); setOpStore(null) })
afterEach(() => { setOpStore(null); vi.restoreAllMocks(); vi.unstubAllGlobals() })

describe('the queue on the phone (IndexedDB)', () => {
  it('a reload keeps the queue: a new page reads back every queued change as it was saved', async () => {
    const a = op({ opId: 'a', itemId: 1, sent: true })
    const b = op({ opId: 'b', itemId: 2, checked: false, queuedAt: 2 })
    const store = opStore()
    await store.put(a)
    await store.put(b)
    const next = reload()
    expect(next).not.toBe(store)
    expect(byId(await next.all())).toEqual([a, b])
  })

  // An app update must still find a queue the last version saved, so the place on disk is fixed.
  it("saves into the phone's IndexedDB where the browser has one: database groflo-offline, store check-ops, one record per op id", async () => {
    const a = op({ opId: 'a' })
    await opStore().put(a)
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const req = indexedDB.open('groflo-offline')
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => reject(req.error)
    })
    const found = await new Promise(resolve => {
      const req = db.transaction('check-ops').objectStore('check-ops').get('a')
      req.onsuccess = () => resolve(req.result)
    })
    db.close()
    expect(found).toEqual(a)
  })

  it('saving an op again under its id updates it (marked sent); a later change to the same item is kept beside it', async () => {
    const store = opStore()
    await store.put(op({ opId: 'a', itemId: 1 }))
    await store.put(op({ opId: 'b', itemId: 1, checked: false }))
    await store.put(op({ opId: 'a', itemId: 1, sent: true }))
    expect(byId(await reload().all()).map(o => [o.opId, o.checked, o.sent])).toEqual([['a', true, true], ['b', false, undefined]])
  })

  it('remove takes one op off the phone and leaves the rest', async () => {
    const store = opStore()
    await store.put(op({ opId: 'a' }))
    await store.put(op({ opId: 'b', itemId: 2 }))
    await store.remove('a')
    expect(ids(await reload().all())).toEqual(['b'])
  })

  it('clearOfflineQueue (sign-out) empties the phone: nothing comes back after a reload', async () => {
    await opStore().put(op({ opId: 'a' }))
    await opStore().put(op({ opId: 'b', itemId: 2 }))
    await clearOfflineQueue()
    expect(await reload().all()).toEqual([])
  })

  it('replace swaps an unsent change for the newer tap and touches nothing else', async () => {
    const store = opStore()
    await store.put(op({ opId: 'a', checked: true }))
    await store.put(op({ opId: 'other', itemId: 2 }))
    await store.replace('a', op({ opId: 'b', checked: false }))
    expect(byId(await reload().all()).map(o => [o.opId, o.checked])).toEqual([['b', false], ['other', true]])
  })

  it('replace is one transaction: when it does not commit, the earlier change is still on the phone', async () => {
    const store = opStore()
    await store.put(op({ opId: 'a', checked: true }))
    failNextCommit()
    const swapped = await store.replace('a', op({ opId: 'b', checked: false })).then(() => true, () => false)
    expect(swapped).toBe(false)
    expect(ids(await reload().all())).toEqual(['a'])
  })

  it('a save resolves only once the phone has committed it: one that does not commit is reported as failed, and nothing is stored', async () => {
    const store = opStore()
    failNextCommit()
    const saved = await store.put(op({ opId: 'a' })).then(() => true, () => false)
    expect(saved).toBe(false)
    expect(await reload().all()).toEqual([])
  })

  it('a failed open fails that save only: the next one opens the database again and is kept', async () => {
    failNextOpen(new DOMException('storage is busy', 'UnknownError'))
    const store = opStore()
    await expect(store.put(op({ opId: 'a' }))).rejects.toMatchObject({ name: 'UnknownError' })
    await store.put(op({ opId: 'b' }))
    expect(ids(await reload().all())).toEqual(['b'])
  })

  it('sign-out is not stopped by storage that cannot be opened: the clear resolves, and the queue is still marked dropped', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    failNextOpen(new DOMException('no storage here', 'InvalidStateError'))
    const before = queueEpoch()
    await expect(clearOfflineQueue()).resolves.toBeUndefined()
    expect(queueEpoch()).toBe(before + 1)
    expect(warn).toHaveBeenCalledTimes(1) // the store did fail
  })
})
