// Admin lazy tabs. Each one fetched whenever its data was null and it was not
// loading. fetchAPI answers null on a failure, the finally flipped loading back to
// false, the effect saw "no data, not loading" and fetched again: an unbounded
// loop for as long as the tab stayed open. Now a tab is tried once (Metrics once
// per period), says "Could not load." when that fails, and tries again only when
// the admin taps Retry.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))
vi.mock('./BrandDealDeepDive', () => ({ BrandDealDeepDive: () => null }))

import { fetchAPI } from '../api'
import { AdminScreen } from './AdminScreen'

// These tests wait on timers and promises in real time. A busy machine (other suites running)
// can stretch a one-second test past vitest's default 5s, so allow more.
vi.setConfig({ testTimeout: 20_000 })

const BUSINESS = '/api/admin/business-metrics'
const CHURN = '/api/admin/churn-risk'
const COHORTS = '/api/admin/cohort-analysis'
const MARKETPLACE = '/api/admin/marketplace-health'
const FEEDBACK = '/api/admin/feedback'

// One good payload per lazy tab, and a line each one shows once it has rendered.
const LAZY_TABS = [
  {
    tab: 'Metrics', path: BUSINESS, shown: 'Acceptance Rate',
    data: { days: 30, metrics: [{ date: '2026-11-01', dau: 12, wau: 40, mau: 90, acceptance_rate: 0.5, gross_revenue_cents: 1234, active_deals: 3, active_brands: 2 }] },
    empty: 'No business metrics data available.',
  },
  {
    tab: 'Churn', path: CHURN, shown: '1 user at risk of churning',
    data: { count: 1, at_risk_users: [{ user_id: 'u-1', name: 'Ada', composite_risk: 0.8, signals: [{ type: 'inactive', value: 0.9, days_since_active: 20 }] }] },
    empty: 'No at-risk users detected.',
  },
  {
    tab: 'Cohorts', path: COHORTS, shown: 'Retained',
    data: { cohorts: [{ cohort_week: '2026-10-26', user_count: 10, retained_count: 5, avg_swaps: 1.5 }] },
    empty: 'No cohort data available.',
  },
  {
    tab: 'Health', path: MARKETPLACE, shown: 'Marketplace Health Index',
    data: { health: [{ date: '2026-11-01', supply_score: 50, demand_score: 60, balance_score: 70, health_index: 80 }] },
    empty: 'No marketplace health data available.',
  },
  {
    tab: 'Feedback', path: FEEDBACK, shown: 'Add a thing',
    data: [{ id: 1, user_id: 'u-1', body: 'Add a thing', type: 'idea', urgency: 'low', status: 'done', admin_notes: '', github_issue_url: '', created_at: '2026-11-01T00:00:00Z', updated_at: '2026-11-01T00:00:00Z', user_name: 'Ada' }],
    empty: 'No feedback yet.',
  },
]

// How long a request takes to answer. A real network answers after the page has drawn
// "loading"; an answer in the same tick is batched with it by React, which hides the old
// loop (it stops at two requests). So the default is a short real delay, and a small group
// of tests below runs the key cases with an instant answer as well.
let answerAfterMs = 2

type Reply = () => Promise<unknown>
const answer = (settleWith: (resolve: (v: unknown) => void, reject: (e: Error) => void) => void) =>
  new Promise<unknown>((resolve, reject) => {
    if (answerAfterMs > 0) setTimeout(() => settleWith(resolve, reject), answerAfterMs)
    else settleWith(resolve, reject)
  })
const ok = (data: unknown): Reply => () => answer(resolve => resolve(data))
const failed: Reply = () => answer(resolve => resolve(null))
const throws: Reply = () => answer((_, reject) => reject(new Error('offline')))

/**
 * Fails the first request made after arm(), and answers every other with `data`. The feedback
 * badge asks on mount, before any tab is open, and must not use up the failure.
 */
function failsOnceWhenArmed(data: unknown) {
  let armed = false
  let failuresLeft = 1
  return {
    arm: () => { armed = true },
    reply: (() => (armed && failuresLeft-- > 0 ? failed() : ok(data)())) as Reply,
  }
}

/** Route fetchAPI by path (query string ignored). Anything unlisted answers null, except the feedback badge, which answers an empty list. */
function serve(routes: Record<string, Reply>) {
  vi.mocked(fetchAPI).mockImplementation(((url: string) => {
    const reply = routes[url.split('?')[0]]
    if (reply) return reply()
    return Promise.resolve(url.startsWith(FEEDBACK) ? [] : null)
  }) as never)
}

const urls = (path: string) =>
  vi.mocked(fetchAPI).mock.calls.map(c => String(c[0])).filter(u => u.split('?')[0] === path)

function setup() {
  render(
    <AdminScreen
      showToast={vi.fn()}
      renderHeader={() => <header>HEADER</header>}
      renderToast={() => null}
      transitionStyle={{}}
    />,
  )
}

/**
 * Let the page run, in real time, for `rounds` turns of the event loop. Outside act() on
 * purpose: an act scope never settles while the old code keeps scheduling work, and these
 * tests must fail on that code by counting requests, not by hanging.
 */
async function settle(rounds = 10) {
  const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }
  const before = g.IS_REACT_ACT_ENVIRONMENT
  g.IS_REACT_ACT_ENVIRONMENT = false
  try {
    for (let i = 0; i < rounds; i++) await new Promise(resolve => setTimeout(resolve, 5))
  } finally {
    g.IS_REACT_ACT_ENVIRONMENT = before
  }
}

const open = (tab: string) => fireEvent.click(screen.getByRole('button', { name: new RegExp(`^${tab}`) }))
const period = (days: number) => fireEvent.click(screen.getByRole('button', { name: `${days}d` }))
const retry = () => screen.getByRole('button', { name: 'Retry' })

beforeEach(() => {
  vi.mocked(fetchAPI).mockReset()
  // Overview's plain fetches (deals, payouts).
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({ ok: true, json: () => Promise.resolve([]) } as Response)))
})
afterEach(() => {
  answerAfterMs = 2
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('AdminScreen lazy tabs', () => {
  it('fetches none of the lazy tabs until one is opened', async () => {
    serve({})
    setup()
    await settle()
    for (const p of [BUSINESS, CHURN, COHORTS, MARKETPLACE]) expect(urls(p)).toHaveLength(0)
    // The feedback badge asks once on mount, whatever tab is showing.
    expect(urls(FEEDBACK)).toHaveLength(1)
  })

  describe.each(LAZY_TABS)('$tab tab', ({ tab, path, shown, data, empty }) => {
    const fromTab = (before: number) => urls(path).length - before

    it('a good load renders the tab and sends no further request', async () => {
      serve({ [path]: ok(data) })
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      expect(await screen.findByText(shown)).toBeInTheDocument()
      await settle()
      expect(fromTab(before)).toBe(1)
      expect(screen.queryByText('Could not load.')).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
    })

    it('a failed load is tried once, says so, and offers Retry in place of the empty-data line', async () => {
      serve({ [path]: failed })
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      await settle()
      expect(fromTab(before)).toBe(1)
      expect(await screen.findByText('Could not load.')).toBeInTheDocument()
      expect(retry()).toBeInTheDocument()
      expect(screen.queryByText(empty)).not.toBeInTheDocument()
    })

    it('a request that throws counts as a failure too', async () => {
      serve({ [path]: throws })
      vi.spyOn(console, 'warn').mockImplementation(() => {})
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      await settle()
      expect(fromTab(before)).toBe(1)
      expect(await screen.findByText('Could not load.')).toBeInTheDocument()
    })

    it('Retry sends exactly one more request, and a second failure does not loop', async () => {
      serve({ [path]: failed })
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      await screen.findByText('Could not load.')
      await settle()
      expect(fromTab(before)).toBe(1)

      fireEvent.click(retry())
      await settle()
      expect(fromTab(before)).toBe(2)
      expect(await screen.findByText('Could not load.')).toBeInTheDocument()
      await settle()
      expect(fromTab(before)).toBe(2)
    })

    it('Retry that works shows the tab and removes the failure line', async () => {
      const { arm, reply } = failsOnceWhenArmed(data)
      serve({ [path]: reply })
      setup()
      await settle(2)
      const before = urls(path).length
      arm()
      open(tab)
      await screen.findByText('Could not load.')
      fireEvent.click(retry())
      expect(await screen.findByText(shown)).toBeInTheDocument()
      await settle()
      expect(fromTab(before)).toBe(2)
      expect(screen.queryByText('Could not load.')).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
    })

    it('two taps on Retry in the same tick send one request', async () => {
      serve({ [path]: failed })
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      await screen.findByText('Could not load.')
      const button = retry()
      // One act(): React has not re-rendered between the clicks, so the button is still there for the second.
      act(() => { button.click(); button.click() })
      await settle()
      expect(fromTab(before)).toBe(2)
    })

    it('leaving a failed tab and coming back does not try again by itself', async () => {
      serve({ [path]: failed })
      setup()
      await settle(2)
      const before = urls(path).length
      open(tab)
      await screen.findByText('Could not load.')
      open('Overview')
      open(tab)
      await settle()
      expect(fromTab(before)).toBe(1)
      expect(screen.getByText('Could not load.')).toBeInTheDocument()
    })
  })
})

describe.each(LAZY_TABS)('$tab tab, when the answer comes back in the same tick', ({ tab, path, data, shown }) => {
  beforeEach(() => { answerAfterMs = 0 })

  it('a failed load is tried once, and Retry sends exactly one more', async () => {
    serve({ [path]: failed })
    setup()
    await settle(2)
    const before = urls(path).length
    open(tab)
    await screen.findByText('Could not load.')
    await settle()
    expect(urls(path).length - before).toBe(1)

    fireEvent.click(retry())
    await settle()
    expect(urls(path).length - before).toBe(2)
    expect(screen.getByText('Could not load.')).toBeInTheDocument()
  })

  it('Retry that works shows the tab', async () => {
    const { arm, reply } = failsOnceWhenArmed(data)
    serve({ [path]: reply })
    setup()
    await settle(2)
    arm()
    open(tab)
    await screen.findByText('Could not load.')
    fireEvent.click(retry())
    expect(await screen.findByText(shown)).toBeInTheDocument()
    expect(screen.queryByText('Could not load.')).not.toBeInTheDocument()
  })
})

describe('AdminScreen period change', () => {
  const business = LAZY_TABS[0]

  it('reloads the Metrics once for the new period', async () => {
    serve({ [BUSINESS]: ok(business.data) })
    setup()
    open('Metrics')
    expect(await screen.findByText('Acceptance Rate')).toBeInTheDocument()
    await settle()
    expect(urls(BUSINESS)).toEqual([`${BUSINESS}?days=30`])

    period(7)
    await settle()
    expect(urls(BUSINESS)).toEqual([`${BUSINESS}?days=30`, `${BUSINESS}?days=7`])
    expect(screen.getByText('Acceptance Rate')).toBeInTheDocument()
  })

  it('shows the data again when the admin returns to a period already seen', async () => {
    serve({ [BUSINESS]: ok(business.data) })
    setup()
    open('Metrics')
    await screen.findByText('Acceptance Rate')
    period(7)
    await settle()
    period(30)
    await settle()
    expect(urls(BUSINESS)).toEqual([`${BUSINESS}?days=30`, `${BUSINESS}?days=7`, `${BUSINESS}?days=30`])
    expect(screen.getByText('Acceptance Rate')).toBeInTheDocument()
    expect(screen.queryByText(business.empty)).not.toBeInTheDocument()
  })

  it('a failed Metrics load tries the new period once, and does not loop on it', async () => {
    serve({ [BUSINESS]: failed })
    setup()
    open('Metrics')
    await screen.findByText('Could not load.')
    await settle()
    expect(urls(BUSINESS)).toEqual([`${BUSINESS}?days=30`])

    period(7)
    await settle()
    expect(urls(BUSINESS)).toEqual([`${BUSINESS}?days=30`, `${BUSINESS}?days=7`])
    expect(await screen.findByText('Could not load.')).toBeInTheDocument()
    await settle()
    expect(urls(BUSINESS)).toHaveLength(2)
  })

  it('a period change does not start a loop on another tab that failed', async () => {
    serve({ [CHURN]: failed })
    setup()
    open('Churn')
    await screen.findByText('Could not load.')
    await settle()
    expect(urls(CHURN)).toHaveLength(1)

    period(7)
    await settle()
    const settled = urls(CHURN).length
    expect(settled).toBeLessThanOrEqual(2)
    await settle()
    expect(urls(CHURN)).toHaveLength(settled)
    expect(screen.getByText('Could not load.')).toBeInTheDocument()
  })

  it('clicking the period that is already selected does not reload anything', async () => {
    serve({ [BUSINESS]: ok(business.data) })
    setup()
    open('Metrics')
    await screen.findByText('Acceptance Rate')
    await settle()
    period(30)
    await settle()
    expect(urls(BUSINESS)).toHaveLength(1)
  })
})
