// Store Mode as the shopper in the aisle reads it. StoreMode.test.tsx covers the aisle order,
// check-off, the wake lock while open and the household nudge. This file covers what each row
// and line must say: which brand, how many and what size, how much is left in each aisle, a sync
// line that is true while offline or after a failed send, the store's full name in the order
// request, and a screen lock that is not left on after the shopper has gone.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, within, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))

import { fetchAPI, fetchAction } from '../api'
import { StoreMode } from './StoreMode'
import type { ListItem } from './ItemRow'

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)

function mk(id: number, name: string, department: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: '', department, quantity: 1, size: '', notes: '', source: 'app', checked: false, urgent: false, created_at: '', added_by_name: '', claimed_by_id: null, claimed_by_name: '', swap_savings_cents: 0, emoji: '', ...extra }
}

function props(over: Partial<Parameters<typeof StoreMode>[0]> = {}) {
  return {
    items: [mk(1, 'Milk', 'Dairy & Eggs')], storeName: 'Kroger', onToggle: vi.fn(), onBack: vi.fn(), onDone: vi.fn(),
    pendingCount: 0, syncWaiting: false, justSynced: false, isOffline: false,
    ...over,
  }
}

const row = (name: string) => screen.getByText(name).closest('button')!
const aisle = (name: string) => within(screen.getByRole('region', { name })).getByRole('heading')

beforeEach(() => {
  api.mockReset(); action.mockReset()
  api.mockResolvedValue(null as never); action.mockResolvedValue({ ok: true, status: 200 })
})
afterEach(() => {
  Object.defineProperty(navigator, 'wakeLock', { value: undefined, configurable: true })
})

describe('Store Mode rows', () => {
  it('a row names the brand before the item, and never twice', () => {
    render(<StoreMode {...props({ items: [
      mk(1, 'Whole milk', 'Dairy & Eggs', { brand: 'Horizon' }),
      mk(2, "justin's peanut butter", 'Pantry', { brand: "Justin's" }),
      mk(3, 'Bananas', 'Produce'),
    ] })} />)
    expect(screen.getByText('Horizon Whole milk')).toBeInTheDocument()
    expect(screen.getByText("justin's peanut butter")).toBeInTheDocument()
    expect(screen.getByText('Bananas')).toBeInTheDocument()
  })

  it('a row says how many to pick up and what size; one of something with no size says neither', () => {
    render(<StoreMode {...props({ items: [
      mk(1, 'Milk', 'Dairy & Eggs', { quantity: 2, size: '1 gal' }),
      mk(2, 'Eggs', 'Dairy & Eggs', { size: '12 ct' }),
      mk(3, 'Bread', 'Bakery', { quantity: 3 }),
      mk(4, 'Bananas', 'Produce'),
    ] })} />)
    expect(within(row('Milk')).getByText('2 · 1 gal')).toBeInTheDocument()
    expect(within(row('Eggs')).getByText('12 ct')).toBeInTheDocument()
    expect(within(row('Bread')).getByText('3')).toBeInTheDocument()
    expect(row('Bananas')).toHaveTextContent(/^Bananas$/)
  })

  it('each aisle counts what is left in it and drops the count when it is done; Penny counts one item in the singular', () => {
    render(<StoreMode {...props({ items: [
      mk(1, 'Milk', 'Dairy & Eggs'),
      mk(2, 'Eggs', 'Dairy & Eggs', { checked: true }),
      mk(3, 'Bananas', 'Produce', { checked: true }),
    ] })} />)
    expect(aisle('Dairy & Eggs')).toHaveTextContent(/^Dairy & Eggs1$/)
    expect(aisle('Produce')).toHaveTextContent(/^Produce$/)
    expect(screen.getByText('1 item left.')).toBeInTheDocument()
  })
})

describe('Store Mode sync line', () => {
  it('offline with nothing waiting says just "Offline."', () => {
    render(<StoreMode {...props({ isOffline: true })} />)
    expect(screen.getByRole('status')).toHaveTextContent(/^Offline\.$/)
  })

  it('a send that failed while the browser says online still shows what is waiting', () => {
    render(<StoreMode {...props({ syncWaiting: true, pendingCount: 1 })} />)
    expect(screen.getByRole('status')).toHaveTextContent(/^Offline\. 1 change waiting to sync\.$/)
  })

  it('never says synced while a change is waiting again', () => {
    render(<StoreMode {...props({ justSynced: true, syncWaiting: true, pendingCount: 1 })} />)
    expect(screen.getByRole('status')).toHaveTextContent(/^Offline\. 1 change waiting to sync\.$/)
    expect(screen.queryByText(/synced/)).toBeNull()
  })
})

describe('Store Mode on open', () => {
  it("asks for the aisle order by the store's whole name (a name with & and spaces)", () => {
    render(<StoreMode {...props({ storeName: "Smith's Food & Drug" })} />)
    expect(api).toHaveBeenCalledWith("/api/list/department-order?store=Smith's%20Food%20%26%20Drug")
  })

  it('a screen lock the browser grants after the shopper has left is let go at once', async () => {
    let grant!: (lock: { release: () => Promise<void> }) => void
    const request = vi.fn(() => new Promise<{ release: () => Promise<void> }>(resolve => { grant = resolve }))
    Object.defineProperty(navigator, 'wakeLock', { value: { request }, configurable: true })
    const { unmount } = render(<StoreMode {...props()} />)
    expect(request).toHaveBeenCalledWith('screen')
    unmount()
    const release = vi.fn(async () => {})
    await act(async () => { grant({ release }) })
    expect(release).toHaveBeenCalledTimes(1)
  })
})
