import { useState, useRef, useCallback, useEffect } from 'react'
import { fetchAPI, fetchAction } from '../api'
import { haptic } from '../haptics'
import { track } from '../analytics'
import type { ListItem } from '../components/ItemRow'
import type { SwapOffer } from '../components/SwapCard'
import type { ItemModification } from '../types'
import { withoutSwap, type SkippedItem } from './useSwapState'
import { swapGate } from '../swapGate'

// --- Offline toggle queue types ---
// The queue holds the state the shopper wants, never "flip it": the server owns the state, so a
// replay after a housemate's tap, or a retry after a lost answer, must land on the same result.
interface QueuedToggle {
  itemId: number
  checked: boolean
}

// PATCH /api/list/{id}/toggle or /urgent with the wanted state ({"checked": bool} / {"urgent": bool}).
// With no body the server flips whatever it holds, which undoes a repeat or a second household member.
function patchItemState(id: number, endpoint: 'toggle' | 'urgent', state: { checked: boolean } | { urgent: boolean }) {
  return fetchAPI(`/api/list/${id}/${endpoint}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(state),
  })
}

// G28: a swiped-away item is hidden at once, but its DELETE waits this long so the shopper can undo.
// Owner decision 2026-12-05: 5 seconds.
export const UNDO_WINDOW_MS = 5_000

// The ids of the checked items, for a clear that must delete only the items the shopper saw checked.
export function checkedIds(items: Pick<ListItem, 'id' | 'checked'>[]): number[] {
  return items.filter(i => i.checked).map(i => i.id)
}

// The item's name as its row shows it: the brand first, unless the name already holds it.
export function swipeItemLabel(item: Pick<ListItem, 'name' | 'brand'>): string {
  const brand = item.brand || ''
  return brand && !item.name.toLowerCase().includes(brand.toLowerCase()) ? `${brand} ${item.name}` : item.name
}

interface PendingSwipeDelete {
  item: ListItem
  message: string
  timer: ReturnType<typeof setTimeout>
}

interface UseListStateOptions {
  currentUserId: string | null
  // Callbacks
  showToast: (msg: string, type?: 'success' | 'error') => void
  showChimeIn: (msg: string, duration?: number) => void
  typePennyHome: (msg: string, btns?: { label: string; onClick: () => void }[]) => void
  // Penny offers Undo for a swiped-away item (G28), and takes the offer back when the window ends.
  showUndo?: (message: string, onUndo: () => void) => void
  hideUndo?: (message: string, undone: boolean) => void
  // Swap state (from useSwapState)
  setSwapsByItemId: React.Dispatch<React.SetStateAction<Record<number, SwapOffer>>>
  // Review state (from useSwapState)
  lastAdded: ListItem[]
  setLastAdded: React.Dispatch<React.SetStateAction<ListItem[]>>
  lastSkipped: SkippedItem[]
  setLastSkipped: React.Dispatch<React.SetStateAction<SkippedItem[]>>
  setShowReviewSheet: React.Dispatch<React.SetStateAction<boolean>>
  // Done state: Penny's line says it (one interruption at a time)
  setShowDoneToast: React.Dispatch<React.SetStateAction<boolean>>
  setPennyChimeIn: React.Dispatch<React.SetStateAction<string | null>>
  // Modal navigation
  pushModalState: () => void
  popModalState: () => void
}

export function useListState(options: UseListStateOptions) {
  // Keep stable refs for callbacks to avoid stale closures
  const optRef = useRef(options)
  optRef.current = options

  // --- Online/offline tracking (self-contained, no dependency on useAuthState) ---
  const [isOffline, setIsOffline] = useState(!navigator.onLine)

  useEffect(() => {
    const goOnline = () => setIsOffline(false)
    const goOffline = () => setIsOffline(true)
    window.addEventListener('online', goOnline)
    window.addEventListener('offline', goOffline)
    return () => {
      window.removeEventListener('online', goOnline)
      window.removeEventListener('offline', goOffline)
    }
  }, [])

  // Ref mirror of isOffline for use in async handlers (avoids stale closures)
  const isOfflineRef = useRef(isOffline)
  isOfflineRef.current = isOffline

  // --- Offline toggle queue (ephemeral — ref, not localStorage) ---
  const toggleQueueRef = useRef<QueuedToggle[]>([])
  const [pendingToggleCount, setPendingToggleCount] = useState(0)
  const replayingRef = useRef(false)

  // --- Core list state ---
  const [items, setItems] = useState<ListItem[]>([])
  const sortItems = (arr: ListItem[]) => [...arr].sort((a, b) => a.name.localeCompare(b.name))
  const [listLoading, setListLoading] = useState(true)
  // True when the last attempt to load the list failed. It never clears the list: a refresh that
  // fails leaves the last good list on screen. A good load clears it.
  const [listLoadFailed, setListLoadFailed] = useState(false)
  // fetchAPI answers a 401 with null, like any failed request, after the app's session handler has
  // already sent the shopper to sign in. The handler tells us (noteSessionExpired) so that a load
  // which ended that way is not reported as a failed list.
  const sessionExpiredCountRef = useRef(0)
  const noteSessionExpired = useCallback(() => { sessionExpiredCountRef.current += 1 }, [])
  const [expandedDepts, setExpandedDepts] = useState<Set<string>>(new Set())

  // --- Selected item / edit state ---
  const [selectedItem, setSelectedItem] = useState<ListItem | null>(null)
  const [editForm, setEditForm] = useState({ name: '', brand: '', dept: '', qty: 1, size: '', notes: '' })
  const [displayBrand, setDisplayBrand] = useState('')
  const [editLoading] = useState(false)
  const [itemHistory, setItemHistory] = useState<ItemModification[]>([])

  // --- New item highlight ---
  const [newItemIds, setNewItemIds] = useState<Set<number>>(new Set())
  const newItemTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  // --- Review return navigation ---
  const [returnToReview, setReturnToReview] = useState(false)

  // --- Dept scroll refs ---
  const deptRefs = useRef<Record<string, HTMLDivElement | null>>({})

  // --- Utility: patch a single item ---
  const updateItem = (id: number, updates: Partial<ListItem>) =>
    setItems(prev => prev.map(item => item.id === id ? { ...item, ...updates } : item))

  // --- Check if all items are done ---
  const checkAllDone = (next: ListItem[]) => {
    if (next.length > 0 && next.every(i => i.checked)) {
      setTimeout(() => {
        optRef.current.setShowDoneToast(true)
      }, 300)
    }
  }

  // --- Reload list from server ---
  const reloadList = async () => {
    const expiredBefore = sessionExpiredCountRef.current
    const offerStamp = swapGate.stamp()
    // The list and its pending swaps are independent reads — fetch them in
    // parallel so list load (initial load and every SSE refresh) is one round
    // trip, not two. Swaps are optional, so a swaps failure never blocks items.
    const [data, swaps] = await Promise.all([
      fetchAPI('/api/list'),
      fetchAPI('/api/list/swaps').catch(() => null),
    ])
    // null is a network error, a 5xx or bad JSON (the list failed to load), or a 401 (the session
    // ended and the app has moved to sign-in). Only the first is a failed load. Items are left as
    // they are, so a failed refresh keeps the last good list.
    setListLoadFailed(!data && sessionExpiredCountRef.current === expiredBefore)
    if (data) {
      // A row the shopper swiped away stays hidden while its delete is pending or in flight, even
      // when a reload (an SSE list-update from a housemate) brings it back from the server.
      const hidden = hiddenIds()
      const loaded = sortItems((Array.isArray(data) ? data as ListItem[] : []).filter(i => !hidden.has(i.id)))
      setItems(loaded)
      setExpandedDepts(prev => {
        if (prev.size > 0) return prev // preserve user's expand/collapse choices
        const depts = new Set(loaded.map(i => i.department))
        return depts
      })
    }
    // Pending swaps come from the server, which drops any it would no longer
    // show (deals turned off, an allergen, a changed item). A good answer
    // replaces what the app held (an empty one clears it); a failed read keeps
    // it. An answer to a request that started before sponsored deals were
    // turned off here is stale and is dropped (swapGate).
    if (Array.isArray(swaps) && swapGate.isCurrent(offerStamp)) {
      const byItem: Record<number, SwapOffer> = {}
      for (const s of swaps) byItem[(s as SwapOffer).item_id] = s as SwapOffer
      optRef.current.setSwapsByItemId(byItem)
    }
    setListLoading(false)
  }

  // --- Open item detail sheet ---
  const openDetail = (item: ListItem) => {
    optRef.current.pushModalState()
    setSelectedItem(item)
    setEditForm({ name: item.name, brand: item.brand, dept: item.department, qty: item.quantity || 1, size: item.size, notes: item.notes || '' })
    setDisplayBrand(item.brand)
    setItemHistory([])
    fetchAPI(`/api/list/${item.id}/history`)
      .then(data => setItemHistory(Array.isArray(data) ? data as ItemModification[] : []))
      .catch(e => console.warn('[load] item history failed:', e))
  }

  const openDetailFromReview = (item: ListItem) => {
    optRef.current.setShowReviewSheet(false)
    setReturnToReview(true)
    openDetail(item)
  }

  // --- Close item detail sheet ---
  const closeEditSheet = (deletedId?: number, updatedItem?: ListItem) => {
    optRef.current.popModalState()
    setSelectedItem(null)
    if (returnToReview) {
      setReturnToReview(false)
      if (updatedItem) {
        optRef.current.setLastAdded(prev => prev.map(i => i.id === updatedItem.id ? updatedItem : i))
      }
      if (deletedId) {
        optRef.current.setLastAdded(prev => prev.filter(i => i.id !== deletedId))
        optRef.current.setLastSkipped(prev => prev.filter(s => s.existing_id !== deletedId))
      }
      // Reopen review if there are still items to review
      const hasAdded = deletedId ? optRef.current.lastAdded.some(i => i.id !== deletedId) : optRef.current.lastAdded.length > 0
      const hasSkipped = deletedId ? optRef.current.lastSkipped.some(s => s.existing_id !== deletedId) : optRef.current.lastSkipped.length > 0
      if (hasAdded || hasSkipped) {
        setTimeout(() => optRef.current.setShowReviewSheet(true), 100)
      }
    }
  }

  // The sheet shows the list's copy of its item. When the item leaves the list (a housemate
  // deleted it, a clear took it), close the sheet rather than keep editing a stale copy. Before
  // the first load there is no list to leave.
  useEffect(() => {
    if (listLoading || !selectedItem) return
    if (!items.some(i => i.id === selectedItem.id)) closeEditSheet(selectedItem.id)
  }, [items, selectedItem, listLoading]) // eslint-disable-line react-hooks/exhaustive-deps

  // A department opens on its own when it was not on the list a moment ago (the shopper never
  // closed it), and when it was done (it closes itself then) and has an unchecked item again.
  // Items arrive by reload (a join, a housemate's add) and by edits and unchecks, not only by
  // adds. A department the shopper closed by hand while unfinished stays closed.
  const shownDeptsRef = useRef<{ all: Set<string>; done: Set<string> }>({ all: new Set(), done: new Set() })
  useEffect(() => {
    const all = new Set(items.map(i => i.department))
    const done = new Set([...all].filter(d => items.every(i => i.department !== d || i.checked)))
    const before = shownDeptsRef.current
    const open = [...all].filter(d => !before.all.has(d) || (before.done.has(d) && !done.has(d)))
    shownDeptsRef.current = { all, done }
    if (open.length > 0) setExpandedDepts(prev => new Set([...prev, ...open]))
  }, [items])

  // --- Save edited item ---
  const handleEditSave = async () => {
    if (!selectedItem || !editForm.name.trim() || editLoading) return
    setDisplayBrand(editForm.brand)
    const optimistic: Partial<ListItem> = { name: editForm.name.trim(), brand: editForm.brand.trim(), department: editForm.dept, quantity: editForm.qty, size: editForm.size.trim(), notes: editForm.notes.trim() }
    const oldItem = { ...selectedItem }
    // Optimistic: update UI and close sheet immediately
    setItems(prev => sortItems(prev.map(item => item.id === selectedItem.id ? { ...item, ...optimistic } : item)))
    closeEditSheet(undefined, { ...selectedItem, ...optimistic })
    try {
      const data = await fetchAPI(`/api/list/${selectedItem.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(optimistic),
      })
      if (data) {
        const updated = data as ListItem
        setItems(prev => sortItems(prev.map(item => item.id === updated.id ? updated : item)))
        // A swap offer is bound to the item's name and brand; the server
        // refuses it once either changes, so the card goes now.
        if (updated.name !== oldItem.name || (updated.brand || '') !== (oldItem.brand || '')) {
          optRef.current.setSwapsByItemId(prev => withoutSwap(prev, updated.id))
        }
      } else {
        // Rollback
        setItems(prev => sortItems(prev.map(item => item.id === oldItem.id ? oldItem : item)))
        optRef.current.showToast('Couldn\'t save changes — please try again', 'error')
      }
    } catch {
      setItems(prev => sortItems(prev.map(item => item.id === oldItem.id ? oldItem : item)))
      optRef.current.showToast('Couldn\'t save changes — please try again', 'error')
    }
  }

  // --- Delete item from edit sheet ---
  const handleEditDelete = async () => {
    if (!selectedItem || editLoading) return
    const deletingId = selectedItem.id
    const oldItems = items
    // Optimistic: remove from UI and close sheet immediately
    setItems(prev => prev.filter(item => item.id !== deletingId))
    closeEditSheet(deletingId)
    try {
      const result = await fetchAction(`/api/list/${deletingId}`, { method: 'DELETE' })
      if (!result.ok && result.status !== 401) {
        setItems(oldItems) // Rollback
        optRef.current.showToast('Couldn\'t delete that item — please try again', 'error')
      }
    } catch {
      setItems(oldItems) // Rollback
      optRef.current.showToast('Couldn\'t delete that item — please try again', 'error')
    }
  }

  // --- Toggle item checked ---
  const handleToggle = async (id: number) => {
    haptic.tap()
    // Optimistically update UI immediately regardless of online/offline
    const oldChecked = items.find(i => i.id === id)?.checked
    // The state the shopper wants. It is what we show now and what we send: the server sets it
    // (and answers with the item), so a repeat or a housemate's tap cannot undo it.
    const want = !oldChecked
    setItems(prev => prev.map(item => item.id === id ? { ...item, checked: want } : item))

    if (isOfflineRef.current) {
      // Queue the wanted state for replay when back online. Last write wins per item: a newer tap
      // replaces the queued state for that item. Two taps do not cancel out, because the item may
      // have changed on the server meanwhile; the final state is replayed and the server sets it.
      const wasEmpty = toggleQueueRef.current.length === 0
      const entry: QueuedToggle = { itemId: id, checked: want }
      const existing = toggleQueueRef.current.findIndex(q => q.itemId === id)
      if (existing >= 0) {
        toggleQueueRef.current[existing] = entry
      } else {
        toggleQueueRef.current.push(entry)
      }
      setPendingToggleCount(toggleQueueRef.current.length)
      // Show Penny message only when the queue was empty (avoid toast storms)
      if (wasEmpty) {
        optRef.current.typePennyHome("Changes will sync when you're back online.")
      }
      return
    }

    try {
      const data = await patchItemState(id, 'toggle', { checked: want })
      if (data) {
        const updated = data as ListItem
        setItems(prev => { const next = prev.map(item => item.id === updated.id ? updated : item); checkAllDone(next); return next })
      } else {
        updateItem(id, { checked: oldChecked })
        optRef.current.showToast('Couldn\'t update that item — please try again', 'error')
      }
    } catch {
      updateItem(id, { checked: oldChecked })
      optRef.current.showToast("Hmm, that change didn't stick. Try again?", 'error')
    }
  }

  // --- Replay queued toggles when coming back online ---
  const replayToggleQueue = useCallback(async () => {
    if (replayingRef.current) return
    const queue = [...toggleQueueRef.current]
    if (queue.length === 0) return

    replayingRef.current = true
    let failures = 0

    // Fire sequentially to avoid race conditions
    for (const entry of queue) {
      try {
        const data = await patchItemState(entry.itemId, 'toggle', { checked: entry.checked })
        if (data) {
          const updated = data as ListItem
          setItems(prev => prev.map(item => item.id === updated.id ? updated : item))
          // Remove the entry that was sent. A newer state queued for the same item while this one
          // was in flight replaced it in the queue, and stays.
          toggleQueueRef.current = toggleQueueRef.current.filter(q => q !== entry)
          setPendingToggleCount(toggleQueueRef.current.length)
        } else {
          failures++
        }
      } catch {
        failures++
      }
    }

    replayingRef.current = false

    if (failures > 0 && toggleQueueRef.current.length > 0) {
      optRef.current.showToast(
        `${failures} change${failures > 1 ? 's' : ''} couldn't sync — they'll retry next time`,
        'error'
      )
    } else if (failures === 0) {
      optRef.current.typePennyHome('All caught up!')
      // Check if all items done after sync
      setItems(prev => { checkAllDone(prev); return prev })
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Watch for online transition and replay
  const wasOfflineRef = useRef(isOffline)
  useEffect(() => {
    const wasOffline = wasOfflineRef.current
    wasOfflineRef.current = isOffline
    // Transition from offline -> online: replay queued toggles
    if (wasOffline && !isOffline && toggleQueueRef.current.length > 0) {
      replayToggleQueue()
    }
  }, [isOffline, replayToggleQueue])

  // --- Toggle urgent ---
  const handleUrgentToggle = async (id: number) => {
    haptic.double()
    const was = items.find(i => i.id === id)?.urgent
    updateItem(id, { urgent: !was })
    try {
      const data = await patchItemState(id, 'urgent', { urgent: !was })
      if (data) {
        const updated = data as ListItem
        updateItem(updated.id, updated)
        const label = updated.name || 'it'
        optRef.current.showChimeIn(updated.urgent ? `Marked ${label} as urgent!` : `${label} back to normal`, 3000)
      } else {
        updateItem(id, { urgent: was })
        optRef.current.showToast('Couldn\'t update that item — please try again', 'error')
      }
    } catch {
      updateItem(id, { urgent: was })
      optRef.current.showToast("Hmm, that change didn't stick. Try again?", 'error')
    }
  }

  // --- Claim item ---
  const handleClaim = async (id: number) => {
    const oldItem = items.find(i => i.id === id)
    const wasClaimed = oldItem?.claimed_by_id === optRef.current.currentUserId
    updateItem(id, { claimed_by_id: wasClaimed ? null : optRef.current.currentUserId, claimed_by_name: '' })
    try {
      const data = await fetchAPI(`/api/list/${id}/claim`, { method: 'PATCH' })
      if (data) {
        const updated = data as ListItem
        updateItem(updated.id, updated)
        optRef.current.showChimeIn(updated.claimed_by_id ? `You claimed ${updated.name}!` : `Unclaimed ${updated.name}`, 3000)
      } else {
        if (oldItem) updateItem(id, oldItem)
        optRef.current.showToast('Couldn\'t claim that item — please try again', 'error')
      }
    } catch {
      if (oldItem) updateItem(id, oldItem)
      optRef.current.showToast("Couldn't claim that item. Try again?", 'error')
    }
  }

  // --- Swipe delete (deferred, G28) ---
  // The row is hidden and Penny offers Undo. Nothing is sent until the window ends, a second
  // swipe, another Penny message, leaving the home screen, or the page being hidden. Undo just
  // shows the row again: the server never deleted it, so nothing is re-inserted or restored.
  const itemsRef = useRef(items)
  itemsRef.current = items
  const pendingDeleteRef = useRef<PendingSwipeDelete | null>(null)
  // Ids whose DELETE has been sent and not yet answered.
  const deletingIdsRef = useRef<Set<number>>(new Set())
  const hiddenIds = () => {
    const hidden = new Set(deletingIdsRef.current)
    if (pendingDeleteRef.current) hidden.add(pendingDeleteRef.current.item.id)
    return hidden
  }

  const sendSwipeDelete = async (item: ListItem, keepalive: boolean) => {
    deletingIdsRef.current.add(item.id)
    track('item_swipe_delete_committed')
    let rollback = false
    let changed = false
    try {
      // When the page is going away the request must leave now and outlive it: keepalive, sent in
      // this tick with the pennyai session cookie (the server checks the cookie first), never
      // after waiting for a Clerk token. If it is lost, the item was never deleted and comes back
      // on the next load (fail-safe).
      // The version seen at swipe time: the server deletes only while the row is unchanged.
      const url = `/api/list/${item.id}${item.version ? `?version=${encodeURIComponent(item.version)}` : ''}`
      const result = keepalive
        ? await fetch(url, { method: 'DELETE', keepalive: true, credentials: 'include' }).then(r => ({ ok: r.ok, status: r.status }))
        : await fetchAction(url, { method: 'DELETE' })
      // 404: already gone (a housemate removed it). 401: the session handler takes over.
      // 409: the item changed in the window (a housemate or the server), so the server kept it.
      changed = result.status === 409
      rollback = !result.ok && !changed && result.status !== 401 && result.status !== 404
    } catch {
      rollback = true
    }
    deletingIdsRef.current.delete(item.id)
    if (changed) {
      optRef.current.showToast('This item just changed, so it stayed on your list.')
      reloadList().catch(() => {}) // server truth: shows their change
    } else if (rollback) {
      setItems(prev => prev.some(i => i.id === item.id) ? prev : sortItems([...prev, item]))
      optRef.current.showToast('Couldn\'t delete that item — please try again', 'error')
      reloadList().catch(() => {}) // server truth: a housemate may have changed it meanwhile
    }
  }

  // Send the pending delete now. Safe to call at any time; a second call does nothing.
  // keepalive: the page is being hidden or left, so the request must outlive it.
  const commitPendingDelete = useCallback((keepalive = false) => {
    const pending = pendingDeleteRef.current
    if (!pending) return
    pendingDeleteRef.current = null
    clearTimeout(pending.timer)
    optRef.current.hideUndo?.(pending.message, false)
    void sendSwipeDelete(pending.item, keepalive)
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // The message Penny shows for the pending delete, or null when none is pending.
  const pendingUndoMessage = useCallback(() => pendingDeleteRef.current?.message ?? null, [])

  const undoSwipeDelete = (id: number) => {
    const pending = pendingDeleteRef.current
    if (!pending || pending.item.id !== id) return // stale or repeated Undo: nothing to do
    pendingDeleteRef.current = null
    clearTimeout(pending.timer)
    setItems(prev => prev.some(i => i.id === id) ? prev : sortItems([...prev, pending.item]))
    optRef.current.hideUndo?.(pending.message, true)
    track('item_swipe_undo')
    reloadList().catch(() => {}) // server truth
  }

  const handleSwipeDelete = useCallback((id: number) => {
    haptic.heavy()
    if (pendingDeleteRef.current?.item.id === id) return
    const item = itemsRef.current.find(i => i.id === id)
    if (!item) return
    commitPendingDelete() // a second swipe ends the first one's window
    setItems(prev => prev.filter(i => i.id !== id))
    const message = `Removed ${swipeItemLabel(item)}.`
    const timer = setTimeout(() => commitPendingDelete(), UNDO_WINDOW_MS)
    pendingDeleteRef.current = { item, message, timer }
    optRef.current.showUndo?.(message, () => undoSwipeDelete(id))
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Hiding or leaving the page ends the window at once.
  useEffect(() => {
    const onVisibility = () => { if (document.visibilityState === 'hidden') commitPendingDelete(true) }
    const onPageHide = () => commitPendingDelete(true)
    window.addEventListener('pagehide', onPageHide)
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      window.removeEventListener('pagehide', onPageHide)
      document.removeEventListener('visibilitychange', onVisibility)
      commitPendingDelete(true)
    }
  }, [commitPendingDelete])

  // --- Clear list ---
  // ids, when given, are the items the user saw when they chose to clear: the
  // server deletes only those, so an item a housemate added since then stays.
  const handleClearList = async (all?: boolean, ids?: number[]) => {
    haptic.heavy()
    const oldItems = items
    if (ids) {
      const shown = new Set(ids)
      setItems(prev => prev.filter(i => !shown.has(i.id) || (!all && !i.checked))); setExpandedDepts(new Set()); optRef.current.setShowDoneToast(false); optRef.current.setPennyChimeIn(null)
    } else if (all) {
      setItems([]); setExpandedDepts(new Set()); optRef.current.setShowDoneToast(false); optRef.current.setPennyChimeIn(null)
    } else {
      setItems(prev => prev.filter(i => !i.checked)); setExpandedDepts(new Set()); optRef.current.setShowDoneToast(false); optRef.current.setPennyChimeIn(null)
    }
    optRef.current.typePennyHome('List cleared — ready for a fresh start!')
    const url = all ? '/api/list/clear?all=true' : '/api/list/clear'
    const result = await fetchAction(url, ids
      ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ids }) }
      : { method: 'POST' })
    if (!result.ok && result.status !== 401) {
      setItems(oldItems) // Rollback
      optRef.current.showToast('Couldn\'t clear your list — please try again', 'error')
    }
  }

  // --- Toggle department expand/collapse ---
  const handleDeptClick = (dept: string) => {
    haptic.tap()
    setExpandedDepts(prev => {
      const next = new Set(prev)
      if (next.has(dept)) {
        next.delete(dept)
      } else {
        next.add(dept)
        setTimeout(() => {
          deptRefs.current[dept]?.scrollIntoView({ behavior: 'smooth', block: 'start' })
        }, 0)
      }
      return next
    })
  }

  return {
    // State
    items, setItems,
    listLoading, setListLoading,
    listLoadFailed, noteSessionExpired,
    expandedDepts, setExpandedDepts,
    selectedItem, setSelectedItem,
    editForm, setEditForm,
    displayBrand, setDisplayBrand,
    editLoading,
    itemHistory, setItemHistory,
    newItemIds, setNewItemIds,
    newItemTimerRef,
    returnToReview, setReturnToReview,
    deptRefs,
    // Offline toggle queue
    pendingToggleCount,
    // Utilities
    sortItems,
    updateItem,
    checkAllDone,
    // Handlers
    reloadList,
    openDetail,
    openDetailFromReview,
    closeEditSheet,
    handleEditSave,
    handleEditDelete,
    handleToggle,
    handleUrgentToggle,
    handleClaim,
    handleSwipeDelete,
    commitPendingDelete,
    pendingUndoMessage,
    handleClearList,
    handleDeptClick,
  }
}
