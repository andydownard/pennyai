// =============================================================================
// Durable offline check-off queue (FIX_LIST row 29, Build requirement 7).
//
// One IndexedDB store holds "set checked to X" operations, each with an
// operation id (the server applies an id once) and the item version the
// shopper saw (the server refuses a stale one and answers with the current
// item). Operations carry the account and household they were made in; any
// other scope's operations are dropped, never sent. A reload in the store
// keeps the queue. The hook in hooks/useListState.ts owns the sending.
// =============================================================================

export interface CheckOp {
  opId: string
  scope: string // queueScope(account, household) when it was queued; '' before /auth/me answered
  // The account and household it was queued in. Sent with the op; the server refuses it from any
  // other session (409, reason "scope"). Null until /auth/me has answered.
  userId: string | null
  householdId: number | null
  itemId: number
  checked: boolean
  version?: number // the item version the shopper saw; absent for an older server
  sent?: boolean // tried at least once: the server may have it, so never replace it
  queuedAt: number
}

export interface OpStore {
  all(): Promise<CheckOp[]>
  put(op: CheckOp): Promise<void>
  // Remove one op and store another in a single transaction (a newer tap replaces an unsent one).
  replace(oldOpId: string, op: CheckOp): Promise<void>
  remove(opId: string): Promise<void>
  clear(): Promise<void>
}

export function memoryOpStore(): OpStore {
  const ops = new Map<string, CheckOp>()
  return {
    all: async () => [...ops.values()].map(o => ({ ...o })),
    put: async op => { ops.set(op.opId, { ...op }) },
    replace: async (oldOpId, op) => { ops.delete(oldOpId); ops.set(op.opId, { ...op }) },
    remove: async opId => { ops.delete(opId) },
    clear: async () => { ops.clear() },
  }
}

const DB_NAME = 'groflo-offline'
const STORE = 'check-ops'

function indexedDbOpStore(): OpStore {
  let dbp: Promise<IDBDatabase> | null = null
  const open = () => {
    dbp ??= new Promise<IDBDatabase>((resolve, reject) => {
      const req = indexedDB.open(DB_NAME, 1)
      req.onupgradeneeded = () => { req.result.createObjectStore(STORE, { keyPath: 'opId' }) }
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => { dbp = null; reject(req.error) }
    })
    return dbp
  }
  // Resolves when the transaction commits, so a write is on disk before the caller goes on.
  const run = async <T>(mode: IDBTransactionMode, fn: (s: IDBObjectStore) => IDBRequest<T>): Promise<T> => {
    const db = await open()
    return new Promise<T>((resolve, reject) => {
      const tx = db.transaction(STORE, mode)
      const req = fn(tx.objectStore(STORE))
      tx.oncomplete = () => resolve(req.result)
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error)
    })
  }
  return {
    all: () => run('readonly', s => s.getAll() as IDBRequest<CheckOp[]>),
    put: op => run('readwrite', s => s.put(op)).then(() => {}),
    // Both requests in one transaction: either both commit or neither does.
    replace: (oldOpId, op) => run('readwrite', s => { s.delete(oldOpId); return s.put(op) }).then(() => {}),
    remove: opId => run('readwrite', s => s.delete(opId)).then(() => {}),
    clear: () => run('readwrite', s => s.clear()).then(() => {}),
  }
}

let current: OpStore | null = null

/** The queue's store: IndexedDB, or memory where the browser has none. */
export function opStore(): OpStore {
  current ??= typeof indexedDB === 'undefined' || !indexedDB ? memoryOpStore() : indexedDbOpStore()
  return current
}

/** Tests swap the store; null goes back to the default. */
export function setOpStore(s: OpStore | null) {
  current = s
}

// Bumped by every clear. A queue held in memory checks it before sending, so a sign-out
// elsewhere in the app also drops the copy in memory.
let epoch = 0
export function queueEpoch(): number {
  return epoch
}

/** Drop every queued operation (sign-out, household change). Never throws. */
export async function clearOfflineQueue(): Promise<void> {
  epoch++
  await opStore().clear().catch(e => console.warn('[offline-queue] clear failed:', e))
}

/**
 * The scope a queue belongs to: account and household. Until the server has confirmed both there
 * is no scope (''), and nothing is dropped or sent.
 */
export function queueScope(userId: string | null | undefined, householdId: number | null | undefined): string {
  return userId && typeof householdId === 'number' ? `${userId}:${householdId}` : ''
}

/** Text for a failed write to the phone's storage. */
export const STORAGE_FAILED_TEXT = "Couldn't save this change on your phone."

export function newOpId(): string {
  const c = globalThis.crypto
  if (c && typeof c.randomUUID === 'function') return c.randomUUID()
  const bytes = new Uint8Array(16)
  if (c && typeof c.getRandomValues === 'function') c.getRandomValues(bytes)
  else for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
}

/** Items as the shopper should see them: each queued item at its newest wanted state. */
export function overlayOps<T extends { id: number; checked: boolean }>(items: T[], ops: CheckOp[]): T[] {
  if (ops.length === 0) return items
  const want = new Map<number, boolean>()
  for (const o of ops) want.set(o.itemId, o.checked)
  return items.map(i => (want.has(i.id) && want.get(i.id) !== i.checked ? { ...i, checked: want.get(i.id)! } : i))
}

/**
 * The quiet sync line. "All changes synced." only once the server has
 * acknowledged every queued change; nothing at all in the normal online case.
 */
export function syncStatusText(s: { waiting: boolean; justSynced: boolean; count: number }): string {
  if (s.waiting) {
    if (s.count === 0) return 'Offline.'
    return `Offline. ${s.count} change${s.count === 1 ? '' : 's'} waiting to sync.`
  }
  return s.justSynced ? 'All changes synced.' : ''
}
