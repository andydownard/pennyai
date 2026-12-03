// Saved lists: every row shows a real age, and a tap on Load loads once.
//
// GET /api/saved-lists sends created_at and no updated_at, so the age read
// "NaNmo ago" on every row. And Load closed its confirm only after the response,
// so a second tap sent a second POST /api/saved-lists/{id}/load, which adds the
// quantities again on the server.

import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor, fireEvent, act } from '@testing-library/react'

vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { SavedListsScreen } from './SavedListsScreen'

// These tests wait on timers and promises in real time. A busy machine (other suites running)
// can stretch a one-second test past vitest's default 5s, so allow more.
vi.setConfig({ testTimeout: 20_000 })

const MIN = 60_000
const HOUR = 60 * MIN
const DAY = 24 * HOUR
const iso = (msAgo: number) => new Date(Date.now() - msAgo).toISOString()

/** A row as the server sends it today: created_at, no updated_at. */
const row = (over: Record<string, unknown> = {}) => ({
  id: 1, name: 'Weekly Groceries', store_name: 'Kroger', item_count: 12, is_master: false,
  created_at: iso(2 * DAY), ...over,
})

function resp(ok: boolean, body: unknown) {
  return { ok, json: () => Promise.resolve(body) } as Response
}

type Handler = (url: string, init?: RequestInit) => Response | Promise<Response>

function mockFetch(handler: Handler) {
  const f = vi.fn((url: string, init?: RequestInit) => Promise.resolve(handler(url, init)))
  vi.stubGlobal('fetch', f)
  return f
}

function setup() {
  const props = {
    renderHeader: () => <header>HEADER</header>,
    renderToast: () => <div>TOAST</div>,
    transitionStyle: {},
    onShowToast: vi.fn(),
    onNavigateHome: vi.fn(),
  }
  render(<SavedListsScreen {...props} />)
  return props
}

const loadCalls = (f: ReturnType<typeof vi.fn>) => f.mock.calls.filter(c => String(c[0]).endsWith('/load'))

afterEach(() => {
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
})

describe('SavedListsScreen age', () => {
  it('shows how long ago a list was made when the server sends only created_at', async () => {
    mockFetch(() => resp(true, [row()]))
    setup()
    const tile = await screen.findByRole('button', { name: /Weekly Groceries/ })
    expect(tile).toHaveTextContent(/2d ago/)
    expect(tile.textContent).not.toMatch(/NaN/)
  })

  it('prefers updated_at when the server starts sending it', async () => {
    mockFetch(() => resp(true, [row({ updated_at: iso(5 * MIN) })]))
    setup()
    expect(await screen.findByText('5m ago')).toBeInTheDocument()
    expect(screen.queryByText(/2d ago/)).not.toBeInTheDocument()
  })

  it('reads a PostgreSQL timestamp with microseconds', async () => {
    mockFetch(() => resp(true, [row({ created_at: new Date(Date.now() - 3 * HOUR).toISOString().replace('Z', '123Z') })]))
    setup()
    expect(await screen.findByText('3h ago')).toBeInTheDocument()
  })

  it('reads a legacy zone-less timestamp as UTC', async () => {
    // Pin a zone away from UTC so the test bites on any machine (CI runs in UTC): read as
    // local time, this string would be hours in the future and show "just now".
    vi.stubEnv('TZ', 'America/Los_Angeles')
    const zoneless = new Date(Date.now() - 5 * MIN).toISOString().slice(0, 19).replace('T', ' ')
    mockFetch(() => resp(true, [row({ created_at: zoneless })]))
    setup()
    expect(await screen.findByText('5m ago')).toBeInTheDocument()
  })

  it.each([undefined, '', 'not a date'])('shows no age, and never "NaN", for a created_at of %j', async garbage => {
    mockFetch(() => resp(true, [row({ created_at: garbage })]))
    setup()
    const tile = await screen.findByRole('button', { name: /Weekly Groceries/ })
    expect(tile.textContent).not.toMatch(/NaN/)
    expect(tile).toHaveTextContent('12 items')
  })
})

describe('SavedListsScreen Load', () => {
  function pendingLoad() {
    let finish: (r: Response) => void = () => {}
    const f = mockFetch(url => {
      if (url === '/api/saved-lists') return resp(true, [row()])
      return new Promise<Response>(resolve => { finish = resolve }) as unknown as Response
    })
    return { f, finish: (r: Response) => finish(r) }
  }

  async function openConfirm() {
    fireEvent.click(await screen.findByRole('button', { name: /Weekly Groceries/ }))
    return screen.getByRole('button', { name: 'Load' })
  }

  it('closes the confirm at once, while the load is still pending', async () => {
    pendingLoad()
    setup()
    fireEvent.click(await openConfirm())
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('a second tap on Load sends no second request', async () => {
    const { f, finish } = pendingLoad()
    const p = setup()
    const load = await openConfirm()
    fireEvent.click(load)
    fireEvent.click(load)
    expect(loadCalls(f)).toHaveLength(1)
    finish(resp(true, {}))
    await waitFor(() => expect(p.onNavigateHome).toHaveBeenCalledTimes(1))
    expect(loadCalls(f)).toHaveLength(1)
  })

  it('two taps in the same tick send exactly one request', async () => {
    const { f, finish } = pendingLoad()
    const p = setup()
    const load = await openConfirm()
    // One act(): React has not re-rendered between the clicks, so the confirm is still on
    // screen for the second one. Only a ref can stop it.
    act(() => { load.click(); load.click() })
    expect(loadCalls(f)).toHaveLength(1)
    finish(resp(true, {}))
    await waitFor(() => expect(p.onNavigateHome).toHaveBeenCalledTimes(1))
    expect(p.onShowToast).toHaveBeenCalledTimes(1)
  })

  it('a failed load toasts the error, stays put, and the next tap can try again', async () => {
    const f = mockFetch(url => (url === '/api/saved-lists' ? resp(true, [row()]) : resp(false, { error: 'List is empty' })))
    const p = setup()
    fireEvent.click(await openConfirm())
    await waitFor(() => expect(p.onShowToast).toHaveBeenCalledWith('List is empty', 'error'))
    expect(p.onNavigateHome).not.toHaveBeenCalled()
    expect(loadCalls(f)).toHaveLength(1)

    fireEvent.click(await openConfirm())
    await waitFor(() => expect(loadCalls(f)).toHaveLength(2))
    await waitFor(() => expect(p.onShowToast).toHaveBeenCalledTimes(2))
  })

  it('a connection error releases the guard too', async () => {
    const f = vi.fn((url: string) => (url === '/api/saved-lists'
      ? Promise.resolve(resp(true, [row()])) : Promise.reject(new Error('offline'))))
    vi.stubGlobal('fetch', f)
    const p = setup()
    fireEvent.click(await openConfirm())
    await waitFor(() => expect(p.onShowToast).toHaveBeenCalledWith('Connection error', 'error'))
    fireEvent.click(await openConfirm())
    await waitFor(() => expect(loadCalls(f)).toHaveLength(2))
  })

  it('a good load still toasts and goes home once', async () => {
    const f = mockFetch(url => (url === '/api/saved-lists' ? resp(true, [row()]) : resp(true, {})))
    const p = setup()
    fireEvent.click(await openConfirm())
    await waitFor(() => expect(p.onNavigateHome).toHaveBeenCalledTimes(1))
    expect(p.onShowToast).toHaveBeenCalledWith('Loaded Weekly Groceries!')
    expect(loadCalls(f)).toHaveLength(1)
    expect(f).toHaveBeenCalledWith('/api/saved-lists/1/load', { method: 'POST' })
  })
})

// The delete confirm had the same flaw as Load: it closed only after the response, so a second
// tap sent a second DELETE, whose 404 then toasted "Could not delete list" over a delete that worked.
describe('SavedListsScreen Delete', () => {
  const deleteCalls = (f: ReturnType<typeof vi.fn>) =>
    f.mock.calls.filter(c => (c[1] as RequestInit | undefined)?.method === 'DELETE')

  function pendingDelete() {
    let finish: (r: Response) => void = () => {}
    const f = mockFetch(url => {
      if (url === '/api/saved-lists') return resp(true, [row(), row({ id: 2, name: 'Party', item_count: 1 })])
      return new Promise<Response>(resolve => { finish = resolve }) as unknown as Response
    })
    return { f, finish: (r: Response) => finish(r) }
  }

  async function openDeleteConfirm() {
    fireEvent.contextMenu(await screen.findByRole('button', { name: /Weekly Groceries/ }))
    return screen.getByRole('button', { name: 'Delete' })
  }

  it('closes the confirm at once, while the delete is still pending', async () => {
    pendingDelete()
    setup()
    fireEvent.click(await openDeleteConfirm())
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('a second tap on Delete sends no second request, and no false error follows', async () => {
    const { f, finish } = pendingDelete()
    const p = setup()
    const del = await openDeleteConfirm()
    fireEvent.click(del)
    fireEvent.click(del)
    expect(deleteCalls(f)).toHaveLength(1)
    finish(resp(true, {}))
    await waitFor(() => expect(screen.queryByText('Weekly Groceries')).not.toBeInTheDocument())
    expect(p.onShowToast).toHaveBeenCalledTimes(1)
    expect(p.onShowToast).toHaveBeenCalledWith('Deleted Weekly Groceries')
  })

  it('two taps in the same tick send exactly one request', async () => {
    const { f, finish } = pendingDelete()
    setup()
    const del = await openDeleteConfirm()
    act(() => { del.click(); del.click() })
    expect(deleteCalls(f)).toHaveLength(1)
    finish(resp(true, {}))
    await waitFor(() => expect(screen.queryByText('Weekly Groceries')).not.toBeInTheDocument())
  })

  it('a failed delete keeps the row, toasts the error, and the next tap can try again', async () => {
    const f = mockFetch(url => (url === '/api/saved-lists' ? resp(true, [row()]) : resp(false, {})))
    const p = setup()
    fireEvent.click(await openDeleteConfirm())
    await waitFor(() => expect(p.onShowToast).toHaveBeenCalledWith('Could not delete list', 'error'))
    expect(screen.getByText('Weekly Groceries')).toBeInTheDocument()

    fireEvent.click(await openDeleteConfirm())
    await waitFor(() => expect(deleteCalls(f)).toHaveLength(2))
  })

  it('a connection error releases the guard too', async () => {
    const f = vi.fn((url: string, init?: RequestInit) => (url === '/api/saved-lists'
      ? Promise.resolve(resp(true, [row()]))
      : init?.method === 'DELETE' ? Promise.reject(new Error('offline')) : Promise.resolve(resp(true, {}))))
    vi.stubGlobal('fetch', f)
    const p = setup()
    fireEvent.click(await openDeleteConfirm())
    await waitFor(() => expect(p.onShowToast).toHaveBeenCalledWith('Connection error', 'error'))
    fireEvent.click(await openDeleteConfirm())
    await waitFor(() => expect(deleteCalls(f)).toHaveLength(2))
  })
})
