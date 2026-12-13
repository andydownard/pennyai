import { describe, it, expect, vi, beforeEach } from 'vitest'

// FIX_LIST row 51 / review: PostHog gets event names and a short allow-list of
// non-identifying fields, never money amounts, brands or deal IDs.
const capture = vi.fn()
const identifyFn = vi.fn()
const reset = vi.fn()
vi.mock('posthog-js', () => ({ default: { __loaded: true, capture, identify: identifyFn, reset } }))

import { track, analyticsProps, resetAnalytics } from './analytics'

beforeEach(() => { capture.mockClear() })

describe('analytics', () => {
  it('keeps only allow-listed fields', () => {
    expect(analyticsProps({
      deal_id: 7, offer_brand: 'Oatly', discount_cents: 150, cents: 500, total_cents: 900,
      savings: 300, brand: 'Kix', count: 2, method: 'native', source: 'share',
    })).toEqual({ count: 2, method: 'native', source: 'share' })
  })

  it('sends a swap event without its deal, brand or discount', async () => {
    track('swap_offered', { deal_id: 7, offer_brand: 'Oatly', discount_cents: 150 })
    await vi.waitFor(() => expect(capture).toHaveBeenCalled())
    expect(capture).toHaveBeenCalledWith('swap_offered', {})
  })

  it('forgets who was signed in, so the next person on the device starts fresh', async () => {
    resetAnalytics()
    await vi.waitFor(() => expect(reset).toHaveBeenCalledTimes(1))
  })

  it('passes an event with no properties through', async () => {
    track('referral_copied')
    await vi.waitFor(() => expect(capture).toHaveBeenCalled())
    expect(capture).toHaveBeenCalledWith('referral_copied', undefined)
  })
})
