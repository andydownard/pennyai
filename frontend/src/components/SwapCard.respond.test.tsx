// What one tap on a sponsored swap sends. The server counts every decline
// (three and the deal never comes back), so a decline goes out once. A refused
// accept leaves the card working and says nothing was swapped. Every paid swap,
// of every deal type, says who pays and offers "Why this?".

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act, fireEvent } from '@testing-library/react'
import { SwapCard, type SwapOffer } from './SwapCard'
import { useSwapState } from '../hooks/useSwapState'
import type { DealType } from '../types'

vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))
vi.mock('../ab', () => ({ trackEvent: vi.fn() }))
vi.mock('../haptics', () => ({ haptic: { success: vi.fn(), double: vi.fn() } }))

// A busy machine can stall a render for seconds; a timeout inside act() would fail every later test.
vi.setConfig({ testTimeout: 20_000 })

const swap: SwapOffer = {
  deal_id: 7, item_id: 2, offer_brand: 'Magic Spoon', offer_product: 'Cereal',
  discount_cents: 150, offer_price_cents: 598, original_price_cents: 748,
  offer_size: '7 oz', original_size: '18 oz', offer_unit_price: '$1.28/oz', original_unit_price: '$0.33/oz',
  savings_percent: 0, why_bullets: null, deal_type: 'sku_swap',
}

const acceptButton = () => screen.getByRole('button', { name: 'Swap to Magic Spoon Cereal' })
const declineButton = () => screen.getByRole('button', { name: 'Decline swap for Magic Spoon Cereal' })
/** Let the card's fade or spin timer run, and every promise behind it. */
const pass = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => vi.useFakeTimers())
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('SwapCard decline', () => {
  it('sends one decline for this deal and item, once the card has faded', async () => {
    const onDecline = vi.fn()
    render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={onDecline} />)
    fireEvent.click(declineButton())
    await pass(299)
    expect(onDecline).not.toHaveBeenCalled()
    await pass(1)
    expect(onDecline).toHaveBeenCalledTimes(1)
    expect(onDecline).toHaveBeenCalledWith(7, 2)
  })

  it('a second tap during the fade sends nothing more', async () => {
    const onDecline = vi.fn()
    render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={onDecline} />)
    fireEvent.click(declineButton())
    await pass(100)
    fireEvent.click(declineButton())
    await pass(1000)
    expect(onDecline).toHaveBeenCalledTimes(1)
  })

  it('cannot be accepted once it has been declined', async () => {
    const onAccept = vi.fn()
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={vi.fn()} />)
    fireEvent.click(declineButton())
    expect(acceptButton()).toBeDisabled()
    fireEvent.click(acceptButton())
    await pass(1000)
    expect(onAccept).not.toHaveBeenCalled()
  })
})

describe('SwapCard with animations turned off', () => {
  beforeEach(() => vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: true }))))

  it('sends a decline at once, with no fade to wait for', () => {
    const onDecline = vi.fn()
    render(<SwapCard swap={swap} onAccept={vi.fn()} onDecline={onDecline} />)
    fireEvent.click(declineButton())
    expect(onDecline).toHaveBeenCalledTimes(1)
    expect(onDecline).toHaveBeenCalledWith(7, 2)
  })

  it('sends an accept without the spin delay, and still only one', async () => {
    const onAccept = vi.fn(() => new Promise<void>(() => {}))
    render(<SwapCard swap={swap} onAccept={onAccept} onDecline={vi.fn()} />)
    fireEvent.click(acceptButton())
    await pass(0)
    expect(onAccept).toHaveBeenCalledTimes(1)
    expect(onAccept).toHaveBeenCalledWith(7, 2)
    await pass(1000)
    expect(onAccept).toHaveBeenCalledTimes(1)
  })
})

describe('SwapCard disclosure on every paid swap', () => {
  const dealTypes: DealType[] = ['sku_swap', 'bogo', 'trial', 'seasonal', 'fully_free']

  it.each(dealTypes)('a %s deal says Sponsored and the brand, and offers Why this?', dealType => {
    render(<SwapCard swap={{ ...swap, deal_type: dealType, trial_product_name: 'Sampler', trial_size: '2 oz', max_rebate_cents: 349 }} onAccept={vi.fn()} onDecline={vi.fn()} />)
    expect(screen.getByText('Sponsored · Magic Spoon')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Why this?' })).toBeInTheDocument()
  })

  it('keeps both while an accept is on its way, and Why this? still opens', async () => {
    render(<SwapCard swap={swap} itemName="Cereal" onAccept={() => new Promise<void>(() => {})} onDecline={vi.fn()} />)
    fireEvent.click(acceptButton())
    await pass(500)
    expect(screen.getByTestId('swap-spinner')).toBeInTheDocument()
    expect(screen.getByText('Sponsored · Magic Spoon')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Why this?' }))
    expect(screen.getByRole('dialog', { name: 'Why this?' })).toHaveTextContent('Magic Spoon pays Groflo when you swap.')
  })
})

// The card on the swap state the app gives it: taps go to the server through
// useSwapState, and the card is on screen only while the offer is.
describe('SwapCard on the app\'s swap state', () => {
  const jsonRes = (status: number, body: unknown) =>
    ({ status, ok: status >= 200 && status < 300, json: () => Promise.resolve(body) }) as Response

  let fetchMock: ReturnType<typeof vi.fn>
  const sent = () => fetchMock.mock.calls.map(c => JSON.parse(c[1].body))

  function setup(offer: SwapOffer = swap) {
    const opts = {
      setItems: vi.fn(), sortItems: <T,>(a: T) => a, typePennyHome: vi.fn(), showToast: vi.fn(),
      handleSessionExpired: vi.fn(), onAccepted: vi.fn(),
    }
    let state!: ReturnType<typeof useSwapState>
    function Wired() {
      state = useSwapState(opts)
      const shown = state.swapsByItemId[offer.item_id]
      return shown ? <SwapCard swap={shown} onAccept={state.handleSwapAccept} onDecline={state.handleSwapDecline} /> : null
    }
    render(<Wired />)
    act(() => state.setSwapsByItemId({ [offer.item_id]: offer }))
    return opts
  }

  beforeEach(() => {
    fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
  })

  it('a refused accept (409) leaves the card working, says nothing was swapped, and the next tap sends one more', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes(409, { error: 'Swap already accepted' }))
    const opts = setup()
    fireEvent.click(acceptButton())
    await pass(500)
    expect(sent()).toEqual([{ text: 'accept_swap', swap_deal_id: 7, swap_item_id: 2, tz_offset_minutes: 0 - new Date().getTimezoneOffset() }])
    expect(acceptButton()).toBeEnabled()
    expect(screen.queryByTestId('swap-spinner')).not.toBeInTheDocument()
    expect(opts.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error')
    expect(opts.typePennyHome).not.toHaveBeenCalled()
    expect(opts.setItems).not.toHaveBeenCalled()
    expect(opts.onAccepted).not.toHaveBeenCalled()

    fetchMock.mockResolvedValueOnce(jsonRes(201, {}))
    fireEvent.click(acceptButton())
    await pass(500)
    expect(sent()).toHaveLength(2)
    expect(screen.queryByText('Sponsored · Magic Spoon')).not.toBeInTheDocument()
    expect(opts.typePennyHome).toHaveBeenCalledTimes(1)
  })

  // With animations off the card sends a decline the moment it is tapped and has no fade
  // to stop a second tap: the offer leaving the screen on the first tap is what stops it.
  it('with animations off, two taps on decline still send one: the offer is gone after the first', async () => {
    vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: true })))
    fetchMock.mockResolvedValue(jsonRes(201, {}))
    setup()
    const decline = declineButton()
    fireEvent.click(decline)
    expect(screen.queryByText('Sponsored · Magic Spoon')).not.toBeInTheDocument()
    fireEvent.click(decline)
    await pass(1000)
    expect(sent()).toEqual([{ text: 'decline_swap', swap_deal_id: 7, swap_item_id: 2 }])
  })

  it('an accepted swap with no rebate promises no money back', async () => {
    fetchMock.mockResolvedValue(jsonRes(201, {}))
    const opts = setup({ ...swap, discount_cents: 0 })
    fireEvent.click(acceptButton())
    await pass(500)
    expect(opts.typePennyHome).toHaveBeenCalledTimes(1)
    expect(opts.typePennyHome).toHaveBeenCalledWith('Swapped to Magic Spoon.')
  })
})
