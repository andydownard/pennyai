// The trip summary's finish button: one run per tap, and nothing is cleared when the
// checked items could not be saved. Every request is mocked at fetchAPI, which answers
// null when a request fails and the parsed JSON otherwise.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))

import { fetchAPI } from '../api'
import { DoneSummaryModal } from './DoneSummaryModal'
import type { ListItem } from './ItemRow'

const api = vi.mocked(fetchAPI)

const SAVE_FAILED = "I couldn't save your trip. Try again?"
const MASTER = { id: 3, name: 'My Groceries', item_count: 4 }

function mk(id: number, name: string, extra: Partial<ListItem> = {}): ListItem {
  return { id, name, brand: 'B' + id, department: 'Dairy', quantity: 1, size: '', notes: '', checked: false, urgent: false, claimed_by_id: null, claimed_by_name: '', ...extra } as unknown as ListItem
}

/** Two checked items and one not, as at the end of a trip. */
const TRIP_ITEMS = [mk(1, 'Milk', { checked: true }), mk(2, 'Eggs', { checked: true }), mk(3, 'Bread')]
const SAVED_SHAPE = [
  { name: 'Milk', brand: 'B1', department: 'Dairy', quantity: 1, size: '', notes: '' },
  { name: 'Eggs', brand: 'B2', department: 'Dairy', quantity: 1, size: '', notes: '' },
]

function setup(over: Record<string, unknown> = {}) {
  // The order in which the modal calls into the app: cancel, clear, finish.
  const calls: string[] = []
  const props = {
    data: { checkedCount: 2, totalCount: 3, tripStartedAt: null },
    isFirstTrip: false,
    items: TRIP_ITEMS,
    typePennyHome: vi.fn(),
    showToast: vi.fn(),
    handleCancelTrip: vi.fn(async () => { calls.push('cancel') }),
    handleClearList: vi.fn(async () => { calls.push('clear') }),
    onClose: vi.fn(),
    onFinish: vi.fn(() => { calls.push('finish') }),
    onSnapReceipt: vi.fn(),
    ...over,
  }
  const view = render(<DoneSummaryModal {...(props as never)} />)
  return { props, calls, ...view }
}

/** Answer the three saved-list requests the finish button can make. A key left out is a test mistake. */
function replies(r: { lists: unknown; merge?: unknown; create?: unknown }) {
  api.mockImplementation((async (url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    if (url === '/api/saved-lists' && method === 'GET') return r.lists
    if (url === '/api/saved-lists' && method === 'POST') return r.create
    if (/^\/api\/saved-lists\/\d+\/merge$/.test(url) && method === 'POST') return r.merge
    throw new Error(`unexpected request ${method} ${url}`)
  }) as never)
}

const requests = () => api.mock.calls.map(([url, init]) => `${init?.method ?? 'GET'} ${url}`)
const finishButton = () => screen.getByRole('button', { name: 'Clear checked & finish' })
/** Let every promise that is ready run to its end. */
const settle = () => act(() => new Promise<void>(resolve => setTimeout(resolve, 0)))

// Braces matter: vitest runs a function returned from beforeEach as a teardown, and mockReset() returns the mock.
beforeEach(() => { api.mockReset() })

describe('DoneSummaryModal finish: one run per tap', () => {
  it('a second tap while the first save is still running does nothing', async () => {
    api.mockImplementation((() => new Promise(() => {})) as never) // the lists read never answers
    const { props } = setup()
    const finish = finishButton()
    fireEvent.click(finish)
    fireEvent.click(finish)
    expect(requests().filter(r => r === 'GET /api/saved-lists')).toHaveLength(1)
    await waitFor(() => expect(finish).toBeDisabled())
    expect(props.handleClearList).not.toHaveBeenCalled()
  })

  it('two taps in a row create My Groceries once', async () => {
    replies({ lists: [], create: { id: 9, name: 'My Groceries' } })
    const { props } = setup()
    fireEvent.click(finishButton())
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    await settle()
    expect(requests().filter(r => r === 'POST /api/saved-lists')).toHaveLength(1)
    expect(props.handleCancelTrip).toHaveBeenCalledTimes(1)
    expect(props.handleClearList).toHaveBeenCalledTimes(1)
    expect(props.onFinish).toHaveBeenCalledTimes(1)
  })
})

describe('DoneSummaryModal finish: a failed save changes nothing', () => {
  it('a failed create leaves the trip and the list as they were, and says so', async () => {
    replies({ lists: [], create: null })
    const { props } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(api).toHaveBeenCalledTimes(2))
    await settle()
    expect(props.handleCancelTrip).not.toHaveBeenCalled()
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(props.onFinish).not.toHaveBeenCalled()
    expect(props.typePennyHome).not.toHaveBeenCalled() // no "Updated your master grocery list"
    expect(props.showToast).toHaveBeenCalledWith(SAVE_FAILED, 'error')
    // The modal is still up, says so where the person is looking, and the button works again.
    expect(screen.getByRole('alert')).toHaveTextContent(SAVE_FAILED)
    expect(finishButton()).toBeEnabled()
  })

  it('a failed merge into the existing master list clears nothing', async () => {
    replies({ lists: [MASTER], merge: null })
    const { props } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(api).toHaveBeenCalledTimes(2))
    await settle()
    expect(props.handleCancelTrip).not.toHaveBeenCalled()
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(props.onFinish).not.toHaveBeenCalled()
    expect(props.showToast).toHaveBeenCalledWith(SAVE_FAILED, 'error')
  })

  it('when the saved lists cannot be read it does not guess: no second My Groceries list, nothing cleared', async () => {
    replies({ lists: null })
    const { props } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(api).toHaveBeenCalled())
    await settle()
    expect(requests()).toEqual(['GET /api/saved-lists'])
    expect(props.handleCancelTrip).not.toHaveBeenCalled()
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(props.onFinish).not.toHaveBeenCalled()
    expect(props.showToast).toHaveBeenCalledWith(SAVE_FAILED, 'error')
  })

  it('a reply that is not a list of saved lists is a failed read too', async () => {
    replies({ lists: { error: 'nope' } })
    const { props } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(api).toHaveBeenCalled())
    await settle()
    expect(requests()).toEqual(['GET /api/saved-lists'])
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(props.showToast).toHaveBeenCalledWith(SAVE_FAILED, 'error')
  })

  it('the same button tries again after a failed save, and the second try goes through', async () => {
    let creates = 0
    api.mockImplementation((async (_url: string, init?: RequestInit) => {
      if ((init?.method ?? 'GET') === 'GET') return []
      creates++
      return creates === 1 ? null : { id: 9, name: 'My Groceries' }
    }) as never)
    const { props, calls } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.showToast).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(finishButton()).toBeEnabled())
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(creates).toBe(2)
    expect(calls).toEqual(['cancel', 'clear', 'finish'])
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('closing the summary while the save is running leaves the trip and the list alone', async () => {
    let answerLists!: (lists: unknown) => void
    api.mockImplementation((async (_url: string, init?: RequestInit) => {
      if ((init?.method ?? 'GET') === 'GET') return new Promise(resolve => { answerLists = resolve })
      return { id: 9, name: 'My Groceries' }
    }) as never)
    const { props, unmount } = setup()
    fireEvent.click(finishButton())
    unmount() // "Keep shopping", or the back gesture, took the summary away
    answerLists([])
    await settle()
    expect(props.handleCancelTrip).not.toHaveBeenCalled()
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(props.onFinish).not.toHaveBeenCalled()
  })
})

describe('DoneSummaryModal finish: a good save', () => {
  it('merges the checked items into the existing master list, then cancels the trip, clears the list and finishes, in that order', async () => {
    replies({ lists: [MASTER], merge: { success: true, added: 2 } })
    const { props, calls } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(requests()).toEqual(['GET /api/saved-lists', 'POST /api/saved-lists/3/merge'])
    const merge = api.mock.calls[1][1] as RequestInit
    expect(JSON.parse(merge.body as string)).toEqual({ items: SAVED_SHAPE })
    expect(calls).toEqual(['cancel', 'clear', 'finish'])
    expect(props.typePennyHome).toHaveBeenCalledWith('Updated your master grocery list — ask me to load it anytime!')
    expect(props.showToast).not.toHaveBeenCalled()
  })

  it('creates My Groceries with the checked items when there is none yet', async () => {
    replies({ lists: [{ id: 5, name: 'Costco', item_count: 2 }], create: { id: 9, name: 'My Groceries' } })
    const { props, calls } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(requests()).toEqual(['GET /api/saved-lists', 'POST /api/saved-lists'])
    const create = api.mock.calls[1][1] as RequestInit
    expect(JSON.parse(create.body as string)).toEqual({ name: 'My Groceries', items: SAVED_SHAPE })
    expect(calls).toEqual(['cancel', 'clear', 'finish'])
  })

  it('with nothing checked, Finish trip sends no saved-lists request and does not clear', async () => {
    const { props, calls } = setup({
      data: { checkedCount: 0, totalCount: 2, tripStartedAt: null },
      items: [mk(1, 'Milk'), mk(2, 'Eggs')],
    })
    fireEvent.click(screen.getByRole('button', { name: 'Finish trip' }))
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(api).not.toHaveBeenCalled()
    expect(props.handleClearList).not.toHaveBeenCalled()
    expect(calls).toEqual(['cancel', 'finish'])
  })
})

describe('DoneSummaryModal title (a trip is never announced as the first)', () => {
  it('says Nice work! when it is not a first trip, and hands false to onFinish', async () => {
    const { props } = setup({
      data: { checkedCount: 0, totalCount: 2, tripStartedAt: null },
      items: [mk(1, 'Milk'), mk(2, 'Eggs')],
    })
    const dialog = screen.getByRole('dialog', { name: 'Trip summary' })
    expect(dialog).toHaveTextContent('Nice work!')
    expect(dialog).not.toHaveTextContent('First trip complete!')
    fireEvent.click(screen.getByRole('button', { name: 'Finish trip' }))
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledWith(false))
  })

  it('keeps the isFirstTrip prop, so a flag from the server is a one-line change', () => {
    setup({ isFirstTrip: true })
    expect(screen.getByRole('dialog', { name: 'Trip summary' })).toHaveTextContent('First trip complete!')
  })
})

describe('DoneSummaryModal finish clears only the items it saved', () => {
  it('sends the ids of the checked items it saved, checked-only (all is false)', async () => {
    replies({ lists: [MASTER], merge: { ok: true } })
    const { props } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(props.handleClearList).toHaveBeenCalledTimes(1)
    expect(props.handleClearList).toHaveBeenCalledWith(false, [1, 2])
  })

  it('an item a housemate checks off while the save runs is not in the ids', async () => {
    let answerLists: (v: unknown) => void = () => {}
    api.mockImplementation((async (url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      if (url === '/api/saved-lists' && method === 'GET') return new Promise(res => { answerLists = res })
      if (/^\/api\/saved-lists\/\d+\/merge$/.test(url) && method === 'POST') return { ok: true }
      throw new Error(`unexpected request ${method} ${url}`)
    }) as never)
    const { props, rerender } = setup()
    fireEvent.click(finishButton())
    await waitFor(() => expect(api).toHaveBeenCalledTimes(1))
    // The list reloads with Bread checked by a housemate before the save answers.
    const later = [mk(1, 'Milk', { checked: true }), mk(2, 'Eggs', { checked: true }), mk(3, 'Bread', { checked: true })]
    rerender(<DoneSummaryModal {...({ ...props, items: later } as never)} />)
    await act(async () => { answerLists([MASTER]) })
    await waitFor(() => expect(props.onFinish).toHaveBeenCalledTimes(1))
    expect(props.handleClearList).toHaveBeenCalledWith(false, [1, 2])
  })
})
