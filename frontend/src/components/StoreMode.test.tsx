import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, act, waitFor } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))

import { fetchAPI, fetchAction } from '../api'
import { PageIcon } from './PageIcon'
import { StoreMode, storeOrder, listLiveScreen } from './StoreMode'
import type { ListItem } from './ItemRow'

// Store Mode (replaces Trip Planner): the list in the aisle order Penny learned, big rows, tap
// anywhere to check off, checked rows stay in place, a quiet sync line, the screen kept awake,
// and one "Done shopping" button that leads to the receipt flow.

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)
const storeCalls = () => action.mock.calls.filter(c => c[0] === '/api/household/store')

function mk(id: number, name: string, department: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: '', department, quantity: 1, size: '', notes: '', source: 'app', checked: false, urgent: false, created_at: '', added_by_name: '', claimed_by_id: null, claimed_by_name: '', swap_savings_cents: 0, emoji: '', ...extra }
}

const items = [
  mk(1, 'Milk', 'Dairy & Eggs'),
  mk(2, 'Bananas', 'Produce'),
  mk(3, 'Bread', 'Bakery'),
  mk(4, 'Eggs', 'Dairy & Eggs'),
  mk(5, 'Hot sauce', 'Zeta Aisle'),
]

function props(over: Partial<Parameters<typeof StoreMode>[0]> = {}) {
  return {
    items, storeName: 'Kroger', onToggle: vi.fn(), onBack: vi.fn(), onDone: vi.fn(), onOpen: vi.fn(),
    pendingCount: 0, syncWaiting: false, justSynced: false, isOffline: false,
    ...over,
  }
}

type WakeSentinel = { release: ReturnType<typeof vi.fn>; released: boolean }
let sentinels: WakeSentinel[]
let request: ReturnType<typeof vi.fn>

beforeEach(() => {
  api.mockReset(); action.mockReset(); action.mockResolvedValue({ ok: true, status: 200 })
  api.mockResolvedValue({ departments: ['Produce', 'Bakery', 'Dairy & Eggs'], learned: true } as never)
  sentinels = []
  request = vi.fn(async () => {
    const s: WakeSentinel = { release: vi.fn(async () => { s.released = true }), released: false }
    sentinels.push(s)
    return s
  })
  Object.defineProperty(navigator, 'wakeLock', { value: { request }, configurable: true })
})
afterEach(() => {
  Object.defineProperty(navigator, 'wakeLock', { value: undefined, configurable: true })
})

const rowNames = () => screen.getAllByRole('button', { pressed: undefined })
  .filter(b => b.hasAttribute('aria-pressed'))
  .map(b => b.getAttribute('data-name'))

describe('storeOrder', () => {
  it('uses the learned order and adds any other department at the end, A to Z', () => {
    expect(storeOrder(items, ['Produce', 'Bakery', 'Dairy & Eggs'])).toEqual(['Produce', 'Bakery', 'Dairy & Eggs', 'Zeta Aisle'])
  })

  it('without a learned order falls back to the usual store layout', () => {
    const order = storeOrder(items, null)
    expect(order.indexOf('Produce')).toBeLessThan(order.indexOf('Dairy & Eggs'))
    expect(order[order.length - 1]).toBe('Zeta Aisle')
  })

  it('leaves out departments with nothing on the list', () => {
    expect(storeOrder([mk(1, 'Milk', 'Dairy & Eggs')], ['Produce', 'Dairy & Eggs'])).toEqual(['Dairy & Eggs'])
  })
})

describe('StoreMode', () => {
  it('asks for the learned department order for this store and sorts the list by it', async () => {
    const p = props()
    render(<StoreMode {...p} />)
    await waitFor(() => expect(rowNames()).toEqual(['Bananas', 'Bread', 'Eggs', 'Milk', 'Hot sauce']))
    expect(api).toHaveBeenCalledWith('/api/list/department-order?store=Kroger')
    expect(p.onOpen).toHaveBeenCalledTimes(1)
  })

  it('a tap anywhere on a row checks it off', async () => {
    const p = props()
    render(<StoreMode {...p} />)
    fireEvent.click(await screen.findByText('Bananas'))
    expect(p.onToggle).toHaveBeenCalledWith(2)
  })

  it('rows are at least 56px tall and say whether they are checked', async () => {
    render(<StoreMode {...props({ items: [mk(1, 'Milk', 'Dairy & Eggs', { checked: true })] })} />)
    const row = await screen.findByRole('button', { name: /Milk/ })
    expect(row.style.minHeight).toBe('56px')
    expect(row).toHaveAttribute('aria-pressed', 'true')
  })

  it('a checked row stays in place, dimmed and struck through', async () => {
    const { rerender } = render(<StoreMode {...props()} />)
    await waitFor(() => expect(rowNames()[0]).toBe('Bananas'))
    const before = rowNames()
    const next = items.map(i => (i.id === 2 ? { ...i, checked: true } : i))
    rerender(<StoreMode {...props({ items: next })} />)
    expect(rowNames()).toEqual(before)
    expect(screen.getByText('Bananas').style.textDecoration).toBe('line-through')
  })

  it('shows how many changes wait while offline, and "All changes synced." once the server confirmed them', () => {
    const { rerender } = render(<StoreMode {...props({ syncWaiting: true, pendingCount: 2, isOffline: true })} />)
    expect(screen.getByRole('status')).toHaveTextContent('Offline. 2 changes waiting to sync.')
    rerender(<StoreMode {...props({ justSynced: true })} />)
    expect(screen.getByRole('status')).toHaveTextContent('All changes synced.')
    rerender(<StoreMode {...props()} />)
    expect(screen.queryByText(/sync/)).toBeNull()
  })

  it('keeps the screen awake while open, again after the tab comes back, and lets go on close', async () => {
    const { unmount } = render(<StoreMode {...props()} />)
    await waitFor(() => expect(request).toHaveBeenCalledWith('screen'))
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(request).toHaveBeenCalledTimes(2)
    unmount()
    await waitFor(() => expect(sentinels.every(s => s.released)).toBe(true))
  })

  it('works where the browser cannot keep the screen awake', async () => {
    Object.defineProperty(navigator, 'wakeLock', { value: undefined, configurable: true })
    render(<StoreMode {...props()} />)
    expect(await screen.findByText('Bananas')).toBeInTheDocument()
  })

  it('"Done shopping" leads to the receipt flow; back goes to the list', async () => {
    const p = props()
    render(<StoreMode {...p} />)
    fireEvent.click(screen.getByRole('button', { name: 'Done shopping' }))
    expect(p.onDone).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Back to list' }))
    expect(p.onBack).toHaveBeenCalledTimes(1)
  })

  it('says how many items are left, and when everything is checked off', async () => {
    const { rerender } = render(<StoreMode {...props()} />)
    expect(screen.getByText('5 items left.')).toBeInTheDocument()
    rerender(<StoreMode {...props({ items: items.map(i => ({ ...i, checked: true })) })} />)
    expect(screen.getByText('Everything is checked off')).toBeInTheDocument()
    expect(screen.getByText("That's everything.")).toBeInTheDocument()
  })

  it('an empty list says what to do next', async () => {
    const p = props({ items: [] })
    render(<StoreMode {...p} />)
    expect(screen.getByText('Your list is empty')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Go to my list' }))
    expect(p.onBack).toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: 'Done shopping' })).toBeNull()
  })

  it('a failed order request still shows the list', async () => {
    api.mockResolvedValue(null as never)
    render(<StoreMode {...props()} />)
    expect(await screen.findByText('Hot sauce')).toBeInTheDocument()
  })

  it('a row with an accepted paid swap says "Sponsored · Brand"', async () => {
    render(<StoreMode {...props({ items: [mk(1, 'Peanut butter', 'Pantry', { sponsored_brand: "Justin's" }), mk(2, 'Milk', 'Dairy & Eggs')] })} />)
    expect(await screen.findByText("Sponsored · Justin's")).toBeInTheDocument()
    expect(screen.getAllByText(/Sponsored/)).toHaveLength(1)
  })

  it('tells the server which store the household is shopping at, once on open', async () => {
    const { rerender } = render(<StoreMode {...props()} />)
    await waitFor(() => expect(storeCalls()).toHaveLength(1))
    expect(action).toHaveBeenCalledWith('/api/household/store', expect.objectContaining({ method: 'PUT', body: JSON.stringify({ store_name: 'Kroger' }) }))
    rerender(<StoreMode {...props({ items: [] })} />)
    expect(storeCalls()).toHaveLength(1)
  })

  it('tells the household once per open that the shopper is at the store (PR 172 nudge)', async () => {
    const atStore = () => action.mock.calls.filter(c => c[0] === '/api/household/at-store')
    const first = render(<StoreMode {...props({ storeName: null })} />)
    await waitFor(() => expect(atStore()).toHaveLength(1))
    expect(atStore()[0][1]).toMatchObject({ method: 'POST', body: '{}' })
    expect(new Headers((atStore()[0][1] as RequestInit).headers).get('Content-Type')).toBe('application/json')
    first.rerender(<StoreMode {...props({ storeName: null, items: [] })} />) // same open: no second call
    expect(atStore()).toHaveLength(1)
    first.unmount()
    render(<StoreMode {...props({ storeName: null })} />) // a new open
    await waitFor(() => expect(atStore()).toHaveLength(2))
  })

  it('a failed at-store call changes nothing on screen', async () => {
    action.mockRejectedValue(new Error('offline'))
    render(<StoreMode {...props()} />)
    expect(await screen.findByText('Bananas')).toBeInTheDocument()
  })

  it('sends no store when none is chosen', async () => {
    render(<StoreMode {...props({ storeName: null })} />)
    await screen.findByText('Bananas')
    expect(storeCalls()).toHaveLength(0)
  })

  it('the title uses the shared store icon (no hand-drawn icon)', () => {
    const { container } = render(<StoreMode {...props()} />)
    const icon = render(<PageIcon name="store" size={20} />).container.innerHTML
    expect(container.querySelector('header')!.innerHTML).toContain(icon)
  })

  it('live updates and refreshes run on Home and in Store Mode', () => {
    expect(listLiveScreen('home')).toBe(true)
    expect(listLiveScreen('store')).toBe(true)
    expect(listLiveScreen('settings')).toBe(false)
  })

  it('uses no em dash and none of the banned words', async () => {
    const { container } = render(<StoreMode {...props({ syncWaiting: true, pendingCount: 1 })} />)
    await screen.findByText('Bananas')
    const text = container.textContent || ''
    expect(text).not.toContain('—')
    expect(text).not.toMatch(/\bAI\b|assistant|cart|family/i)
  })
})
