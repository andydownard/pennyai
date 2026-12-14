import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useSwapState, type DisambigItem } from './useSwapState'
import type { SwapOffer } from '../components/SwapCard'
import type { ListItem } from '../components/ItemRow'

vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))
vi.mock('../ab', () => ({ trackEvent: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { success: vi.fn(), double: vi.fn() } }))

import { fetchAction } from '../api'
import { swapGate } from '../swapGate'
import { track } from '../analytics'
import { trackEvent } from '../ab'

const swap: SwapOffer = {
  deal_id: 7, item_id: 2, offer_brand: 'Magic Spoon', offer_product: 'Magic Spoon Cereal',
  discount_cents: 150, offer_price_cents: 598, original_price_cents: 748,
  offer_size: '7 oz', original_size: '18 oz', offer_unit_price: '$1.28/oz', original_unit_price: '$0.33/oz',
  savings_percent: 20, why_bullets: null, deal_type: 'bogo',
}

const mkItem = (id: number, brand = ''): ListItem => ({ id, name: `item${id}`, brand } as unknown as ListItem)

function setup() {
  const opts = {
    setItems: vi.fn(),
    sortItems: vi.fn((a: ListItem[]) => a),
    typePennyHome: vi.fn(),
    showToast: vi.fn(),
    handleSessionExpired: vi.fn(),
  }
  const hook = renderHook(() => useSwapState(opts))
  return { opts, ...hook }
}

const jsonRes = (status: number, body: unknown) =>
  ({ status, ok: status >= 200 && status < 300, json: () => Promise.resolve(body) }) as Response

let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('useSwapState initial state', () => {
  it('starts empty', () => {
    const { result } = setup()
    expect(result.current.swapsByItemId).toEqual({})
    expect(result.current.lastAdded).toEqual([])
    expect(result.current.lastSkipped).toEqual([])
    expect(result.current.showReviewSheet).toBe(false)
    expect(result.current.hasReviewedRef.current).toBe(false)
    expect(result.current.pennyDisambig).toEqual([])
    expect(result.current.pennyDisambigIndex).toBe(0)
  })
})

describe('brand swap accept', () => {
  it('posts the accept, removes the card, and tells Penny the receipt deadline', async () => {
    fetchMock.mockResolvedValue(jsonRes(200, { updated: [mkItem(2, 'Magic Spoon')], swap_credits_cents: 150 }))
    const { result, opts } = setup()
    const withDeadline = { ...swap, receipt_by: '2030-12-19T12:00:00Z' }
    act(() => result.current.setSwapsByItemId({ 2: withDeadline, 3: { ...swap, item_id: 3 } }))

    await act(async () => { await result.current.handleSwapAccept(7, 2) })

    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/list/parse')
    expect(init.method).toBe('POST')
    // The shopper's UTC offset at accept: a receipt proves the swap only on or
    // after the acceptance in their local date (owner decision 2026-12-14).
    expect(JSON.parse(init.body)).toEqual({
      text: 'accept_swap', swap_deal_id: 7, swap_item_id: 2, tz_offset_minutes: 0 - new Date().getTimezoneOffset(),
    })
    expect(Object.keys(result.current.swapsByItemId)).toEqual(['3'])
    expect(opts.typePennyHome).toHaveBeenCalledTimes(1)
    expect(opts.typePennyHome).toHaveBeenCalledWith('Swapped to Magic Spoon. Add your receipt by Thu, Dec 19 to get up to $1.50 back.')
    expect(opts.setItems).toHaveBeenCalledTimes(1)
    // the updater merges the server's updated item over the existing one
    const updater = opts.setItems.mock.calls[0][0] as (p: ListItem[]) => ListItem[]
    const merged = updater([mkItem(1), mkItem(2, 'Old')])
    expect(merged.find(i => i.id === 2)?.brand).toBe('Magic Spoon')
    expect(opts.sortItems).toHaveBeenCalled()
  })

  // Review #1: the server's accept-time deadline wins over the offer's.
  it('uses the receipt deadline the accept answer returns, in local time', async () => {
    const by = new Date(Date.now() + 24 * 3600 * 1000)
    fetchMock.mockResolvedValue(jsonRes(201, { receipt_by: by.toISOString() }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: { ...swap, receipt_by: '2030-12-19T12:00:00Z' } }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    const day = by.toLocaleDateString('en-US', { weekday: 'short', month: 'short', day: 'numeric' })
    const time = by.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })
    expect(opts.typePennyHome).toHaveBeenCalledWith(`Swapped to Magic Spoon. Add your receipt by ${day} at ${time} to get up to $1.50 back.`)
  })

  // Review #4: after a first swap the app reloads what needs a receipt.
  it('reloads claim state after a successful accept only', async () => {
    const onAccepted = vi.fn()
    fetchMock.mockResolvedValueOnce(jsonRes(500, { error: 'x' })).mockResolvedValueOnce(jsonRes(201, {}))
    const { result } = renderHook(() => useSwapState({
      setItems: vi.fn(), sortItems: (a: ListItem[]) => a, typePennyHome: vi.fn(), showToast: vi.fn(),
      handleSessionExpired: vi.fn(), onAccepted,
    }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(onAccepted).not.toHaveBeenCalled()
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(onAccepted).toHaveBeenCalledTimes(1)
  })

  // Review #7: a free trial is added, not swapped.
  it('says a free trial was added', async () => {
    fetchMock.mockResolvedValue(jsonRes(201, {}))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: { ...swap, deal_type: 'trial' } }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledWith('Added a free trial of Magic Spoon. Take a photo of your receipt to get up to $1.50 back.')
  })

  // FIX_LIST 46: nothing is celebrated at accept. No confetti, no share card,
  // no first-swap line, and the header number is not touched.
  it('celebrates nothing at accept', async () => {
    vi.useFakeTimers()
    fetchMock.mockResolvedValue(jsonRes(200, { swap_credits_cents: 150 }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledTimes(1)
    expect(opts.typePennyHome).not.toHaveBeenCalledWith(expect.stringMatching(/first swap|nice save|saved/i))
    expect(track).not.toHaveBeenCalledWith('first_swap_celebration', expect.anything())
    expect(track).not.toHaveBeenCalledWith('post_swap_share_shown', expect.anything())
    expect('postSwapShare' in result.current).toBe(false)
    expect(localStorage.getItem('groflo_first_swap')).toBeNull()
  })

  it('says take a photo of your receipt when the offer has no deadline', async () => {
    fetchMock.mockResolvedValue(jsonRes(200, {}))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledWith('Swapped to Magic Spoon. Take a photo of your receipt to get up to $1.50 back.')
  })

  it('uses the fully free rebate cap as the amount back when the server sends no line', async () => {
    fetchMock.mockResolvedValue(jsonRes(201, {}))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: { ...swap, deal_type: 'fully_free', discount_cents: 0, max_rebate_cents: 349 } }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledWith('Swapped to Magic Spoon. Take a photo of your receipt to get up to $3.49 back.')
  })

  it('prefers the server penny_line on a fully_free accept', async () => {
    const FF = 'Nice swap! Snap your receipt within 24 hours to get your rebate.'
    fetchMock.mockResolvedValue(jsonRes(201, { penny_line: FF, receipt_by: '2030-12-19T12:00:00Z' }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: { ...swap, deal_type: 'fully_free', max_rebate_cents: 349 } }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledTimes(1)
    expect(opts.typePennyHome).toHaveBeenCalledWith(FF)
  })

  it('falls back to the server penny_line when the offer is not on screen', async () => {
    const FF_LINE = 'Nice swap! Snap your receipt within 24 hours to get your rebate.'
    fetchMock.mockResolvedValue(jsonRes(201, { message: FF_LINE, penny_line: FF_LINE }))
    const { result, opts } = setup()
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.typePennyHome).toHaveBeenCalledWith(FF_LINE)
  })

  it('says Swapped when neither the offer nor a penny_line is known', async () => {
    fetchMock.mockResolvedValue(jsonRes(200, {}))
    const { result, opts } = setup()
    await act(async () => { await result.current.handleSwapAccept(7, 99) })
    expect(opts.typePennyHome).toHaveBeenCalledWith('Swapped.')
    expect(opts.setItems).not.toHaveBeenCalled()
  })

  it('expires the session on 401 and keeps the card so it can be tapped again', async () => {
    fetchMock.mockResolvedValue(jsonRes(401, {}))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.handleSessionExpired).toHaveBeenCalledTimes(1)
    expect(result.current.swapsByItemId[2]).toBeDefined()
    expect(opts.typePennyHome).not.toHaveBeenCalled()
    expect(opts.showToast).not.toHaveBeenCalled()
  })

  it('keeps the card and shows the server error on a server failure', async () => {
    fetchMock.mockResolvedValue(jsonRes(500, { error: 'Deal expired' }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.showToast).toHaveBeenCalledWith('Deal expired', 'error')
    expect(result.current.swapsByItemId[2]).toBeDefined()
    expect(opts.typePennyHome).not.toHaveBeenCalled()
  })

  it('falls back to a generic message when the error body is not JSON', async () => {
    fetchMock.mockResolvedValue({ status: 500, ok: false, json: () => Promise.reject(new Error('bad')) } as Response)
    const { result, opts } = setup()
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.showToast).toHaveBeenCalledWith("Couldn't accept the swap", 'error')
  })

  it('reports a connection error and keeps the card when the network fails', async () => {
    fetchMock.mockRejectedValue(new Error('offline'))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.showToast).toHaveBeenCalledWith('Connection error — try again', 'error')
    expect(result.current.swapsByItemId[2]).toBeDefined()
  })

  it('can be retried after a failure and then succeeds', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes(500, { error: 'boom' }))
      .mockResolvedValueOnce(jsonRes(200, {}))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(result.current.swapsByItemId[2]).toBeDefined()
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(result.current.swapsByItemId[2]).toBeUndefined()
    expect(opts.typePennyHome).toHaveBeenCalledWith(expect.stringMatching(/^Swapped to Magic Spoon\./))
  })
})

describe('brand swap accept in flight', () => {
  it('sends exactly one request for two overlapping accepts of the same offer', async () => {
    let finish: (r: Response) => void = () => {}
    fetchMock.mockImplementation(() => new Promise<Response>(r => { finish = r }))
    const { result } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))

    let first: Promise<void> = Promise.resolve()
    let second: Promise<void> = Promise.resolve()
    act(() => {
      first = result.current.handleSwapAccept(7, 2)
      second = result.current.handleSwapAccept(7, 2)
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    await act(async () => { finish(jsonRes(200, {})); await first; await second })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('allows another accept once the first has settled with a failure', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes(500, { error: 'boom' })).mockResolvedValueOnce(jsonRes(200, {}))
    const { result } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('on a 400 drops the card at once: the server no longer offers it', async () => {
    fetchMock.mockResolvedValue(jsonRes(400, { error: 'Deal no longer available' }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap, 3: { ...swap, item_id: 3 } }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(result.current.swapsByItemId[2]).toBeUndefined()
    expect(result.current.swapsByItemId[3]).toBeDefined()
    expect(opts.showToast).toHaveBeenCalledWith('Deal no longer available', 'error')
  })

  it('on a 409 shows the generic toast, never the server text, and keeps the card tappable', async () => {
    fetchMock.mockResolvedValue(jsonRes(409, { error: 'Swap already accepted' }))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(opts.showToast).toHaveBeenCalledTimes(1)
    expect(opts.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error')
    expect(opts.showToast).not.toHaveBeenCalledWith('Swap already accepted', 'error')
    expect(result.current.swapsByItemId[2]).toBeDefined()
    // the in-flight guard was released
    fetchMock.mockResolvedValue(jsonRes(200, {}))
    await act(async () => { await result.current.handleSwapAccept(7, 2) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})

describe('brand swap decline', () => {
  it('removes the card at once and tells the server', async () => {
    fetchMock.mockResolvedValue(jsonRes(200, {}))
    const { result } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap, 3: { ...swap, item_id: 3 } }))
    await act(async () => { await result.current.handleSwapDecline(7, 2) })
    expect(Object.keys(result.current.swapsByItemId)).toEqual(['3'])
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/list/parse')
    expect(JSON.parse(init.body)).toEqual({ text: 'decline_swap', swap_deal_id: 7, swap_item_id: 2 })
    expect(track).toHaveBeenCalledWith('swap_declined', { deal_id: 7 })
  })

  it('stays declined and silent when the network fails', async () => {
    fetchMock.mockRejectedValue(new Error('offline'))
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.handleSwapDecline(7, 2) })
    expect(result.current.swapsByItemId[2]).toBeUndefined()
    expect(opts.showToast).not.toHaveBeenCalled()
  })

  it('declining a deal that is not on screen is harmless', async () => {
    fetchMock.mockResolvedValue(jsonRes(200, {}))
    const { result } = setup()
    await act(async () => { await result.current.handleSwapDecline(7, 42) })
    expect(result.current.swapsByItemId).toEqual({})
  })
})

describe('turn off sponsored deals', () => {
  it('saves the setting, clears every offer, and tells Penny', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap, 3: { ...swap, item_id: 3 } }))
    await act(async () => { await result.current.turnOffSponsored() })
    const [url, init] = vi.mocked(fetchAction).mock.calls[0]
    expect(url).toBe('/api/settings')
    expect(init!.method).toBe('PATCH')
    expect(JSON.parse(init!.body as string)).toEqual({ penny_deals: false })
    expect(result.current.swapsByItemId).toEqual({})
    expect(opts.typePennyHome).toHaveBeenCalledWith('Sponsored deals are off.')
  })

  it('makes every offer request already in flight stale', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
    const stamp = swapGate.stamp()
    const { result } = setup()
    await act(async () => { await result.current.turnOffSponsored() })
    expect(swapGate.isCurrent(stamp)).toBe(false)
    expect(swapGate.isCurrent(swapGate.stamp())).toBe(true)
  })

  it('keeps the offers and says so when the save fails', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500 })
    const { result, opts } = setup()
    act(() => result.current.setSwapsByItemId({ 2: swap }))
    await act(async () => { await result.current.turnOffSponsored() })
    expect(result.current.swapsByItemId[2]).toBeDefined()
    expect(opts.showToast).toHaveBeenCalledWith("Couldn't turn off sponsored deals. Try again.", 'error')
    expect(opts.typePennyHome).not.toHaveBeenCalled()
  })

  it('stays quiet on 401', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 401 })
    const { result, opts } = setup()
    await act(async () => { await result.current.turnOffSponsored() })
    expect(opts.showToast).not.toHaveBeenCalled()
  })
})

const d1: DisambigItem = { item_id: 10, product_category: 'cereal', current_brand: 'Cheerios', alternatives: ['Kix', 'Chex'] }
const d2: DisambigItem = { item_id: 11, product_category: 'soap', current_brand: '', alternatives: ['Dial'] }

describe('brand disambiguation', () => {
  it('advances to the next item, then finishes with Penny', () => {
    const { result, opts } = setup()
    act(() => result.current.setPennyDisambig([d1, d2]))
    act(() => result.current.advanceDisambig())
    expect(result.current.pennyDisambigIndex).toBe(1)
    expect(opts.typePennyHome).not.toHaveBeenCalled()
    act(() => result.current.advanceDisambig())
    expect(result.current.pennyDisambig).toEqual([])
    expect(result.current.pennyDisambigIndex).toBe(0)
    expect(opts.typePennyHome).toHaveBeenCalledWith("All set! I'll remember those for next time.")
  })

  it('does nothing on a brand pick when there is no pending item', async () => {
    const { result } = setup()
    await act(async () => { await result.current.handleBrandPick('Kix') })
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('saves a brand pick, updates the list and review, and advances', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
    const { result, opts } = setup()
    act(() => {
      result.current.setPennyDisambig([d1, d2])
      result.current.setLastAdded([mkItem(10), mkItem(11)])
    })
    await act(async () => { await result.current.handleBrandPick('Kix') })

    const [url, init] = vi.mocked(fetchAction).mock.calls[0]
    expect(url).toBe('/api/list/brand-resolve')
    expect(JSON.parse(init!.body as string)).toEqual({ item_id: 10, brand: 'Kix', product_category: 'cereal' })
    const updater = opts.setItems.mock.calls[0][0] as (p: ListItem[]) => ListItem[]
    expect(updater([mkItem(10), mkItem(11)]).map(i => i.brand)).toEqual(['Kix', ''])
    expect(result.current.lastAdded.map(i => i.brand)).toEqual(['Kix', ''])
    expect(result.current.pennyDisambigIndex).toBe(1)
    // not auto-assigned: no onboarding event
    expect(trackEvent).not.toHaveBeenCalled()
  })

  it('tracks a corrected default when an auto-assigned brand is changed', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
    const { result } = setup()
    act(() => result.current.setPennyDisambig([{ ...d1, auto_assigned: true }]))
    await act(async () => { await result.current.handleBrandPick('Kix') })
    expect(trackEvent).toHaveBeenCalledWith('onboarding_v2', 'brand_default_corrected')
  })

  it('tracks a confirmed default when an auto-assigned brand is kept', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
    const { result } = setup()
    act(() => result.current.setPennyDisambig([{ ...d1, auto_assigned: true }]))
    await act(async () => { await result.current.handleBrandPick('Cheerios') })
    expect(trackEvent).toHaveBeenCalledWith('onboarding_v2', 'brand_default_confirmed')
  })

  it('toasts and stays on the item when the save fails', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500 })
    const { result, opts } = setup()
    act(() => result.current.setPennyDisambig([d1, d2]))
    await act(async () => { await result.current.handleBrandPick('Kix') })
    expect(opts.showToast).toHaveBeenCalledWith("Couldn't save brand preference — try again", 'error')
    expect(result.current.pennyDisambigIndex).toBe(0)
    expect(opts.setItems).not.toHaveBeenCalled()
  })

  it('stays quiet on 401 (the session handler already ran)', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 401 })
    const { result, opts } = setup()
    act(() => result.current.setPennyDisambig([d1]))
    await act(async () => { await result.current.handleBrandPick('Kix') })
    expect(opts.showToast).not.toHaveBeenCalled()
  })

  describe('auto-confirm timer', () => {
    beforeEach(() => vi.useFakeTimers())

    it('confirms an auto-assigned brand after 4 seconds', async () => {
      vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
      const { result } = setup()
      act(() => result.current.setPennyDisambig([{ ...d1, auto_assigned: true }]))
      await act(async () => { vi.advanceTimersByTime(3999) })
      expect(fetchAction).not.toHaveBeenCalled()
      await act(async () => { vi.advanceTimersByTime(1) })
      expect(fetchAction).toHaveBeenCalledTimes(1)
      expect(JSON.parse(vi.mocked(fetchAction).mock.calls[0][1]!.body as string).brand).toBe('Cheerios')
      expect(result.current.pennyDisambig).toEqual([])
    })

    it('does not auto-confirm items that were not auto-assigned', async () => {
      const { result } = setup()
      act(() => result.current.setPennyDisambig([d1]))
      await act(async () => { vi.advanceTimersByTime(10000) })
      expect(fetchAction).not.toHaveBeenCalled()
    })

    it('does not auto-confirm an auto-assigned item with no brand', async () => {
      const { result } = setup()
      act(() => result.current.setPennyDisambig([{ ...d2, auto_assigned: true }]))
      await act(async () => { vi.advanceTimersByTime(10000) })
      expect(fetchAction).not.toHaveBeenCalled()
    })

    it('cancels the timer when the user moves on first', async () => {
      const { result } = setup()
      act(() => result.current.setPennyDisambig([{ ...d1, auto_assigned: true }, d2]))
      await act(async () => { vi.advanceTimersByTime(2000) })
      act(() => result.current.advanceDisambig())
      await act(async () => { vi.advanceTimersByTime(10000) })
      expect(fetchAction).not.toHaveBeenCalled()
    })
  })
})
