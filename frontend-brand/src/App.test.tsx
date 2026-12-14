// The brand portal's money and safety rules, driven through the real portal
// against a fake server: Add funds, sign-out, the signed-in brand check, deal
// switching, the deal page's figures and the counts withheld under 5 shoppers.
import { describe, it, expect, vi, beforeEach, afterEach, afterAll } from 'vitest'
import { render, screen, fireEvent, waitFor, within, act, cleanup } from '@testing-library/react'
import { Root } from './App'

// =============================================================================
// FAKE SERVER
// =============================================================================

interface Reply { status?: number; body?: unknown; brand?: string | null }
interface Req { method: string; url: URL; headers: Headers; body: Record<string, unknown> | undefined }
type Route = Reply | ((req: Req) => Reply | Promise<Reply>)

let routes: Record<string, Route> = {}
let requests: Req[] = []

// Routes are "METHOD /path". Every reply names brand 7 (X-Groflo-Brand), as the
// server does for a signed-in brand, unless it says otherwise.
async function fakeFetch(input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> {
  const url = new URL(String(input), 'https://groflo.test')
  const req: Req = {
    method: (init.method || 'GET').toUpperCase(),
    url,
    headers: new Headers(init.headers),
    body: init.body ? JSON.parse(String(init.body)) : undefined,
  }
  requests.push(req)
  const route = routes[`${req.method} ${url.pathname}`]
  const r = (typeof route === 'function' ? await route(req) : route) ?? { status: 404, body: { error: 'Not found' } }
  const brand = r.brand === undefined ? '7' : r.brand
  return new Response(JSON.stringify(r.body ?? {}), { status: r.status ?? 200, headers: brand ? { 'X-Groflo-Brand': brand } : {} })
}

const sent = (method: string, path: string) => requests.filter(r => r.method === method && r.url.pathname === path)

function deferred() {
  let resolve!: (r: Reply) => void
  const promise = new Promise<Reply>(r => { resolve = r })
  return { promise, resolve }
}

const SIGNED_OUT: Reply = { status: 401, body: { error: 'Not signed in' }, brand: null }

const ME = {
  brand_user_id: 7, email: 'pat@acme.test', company_name: 'Acme Foods', verified: true, badge: '',
  balance_cents: 20000, created_at: '2026-11-01T00:00:00Z',
}
const DASHBOARD = {
  total_deals: 1, active_deals: 1, total_swaps: 120, total_accepted: 30, total_declined: 90, accept_rate: 25,
  total_spent_cents: 750, balance_cents: 20000, daily: [], verified_purchases: 12, pending_claims: 3, purchase_rate: 40,
}
const deal = (over: Record<string, unknown> = {}) => ({
  id: 42, competitor_product: "Hellmann's", offer_brand: "Sir Kensington's", offer_product: 'Classic Mayonnaise',
  discount_cents: 400, daily_budget_cents: 10000, budget_spent_cents: 2000, budget_reserved_cents: 0,
  status: 'active', starts_at: '', ends_at: '', deal_type: 'sku_swap',
  offered: 120, accepted: 30, declined: 90, accept_rate: 25, created_at: '2026-12-01T00:00:00Z', ...over,
})
const FUNDING = {
  collected_cents: 20000, held_cents: 1200, spent_cents: 750, fees_cents: 450, rebates_paid_cents: 300,
  owed_cents: 0, available_cents: 18050,
}
const statement = (dealId: number, over: Record<string, unknown> = {}) => ({
  deal_id: dealId, spent_cents: 750, held_cents: 1200, swap_fee_cents: 150, hold_cap_cents: 400,
  funded: true, paused_for_funds: false, out_of_budget: false, receipt_by: '2026-12-20T18:00:00Z', lines: [],
  accepted: 94, proven: 30, paid: 28, cost_per_proven_cents: 642, ...over,
})
const line = (over: Record<string, unknown>) => ({
  kind: 'accepted', acceptance_id: 82, created_at: '2026-12-12T17:42:00Z',
  fee_cents: 0, held_cents: 0, paid_cents: 0, released_cents: 0, change_cents: 0, ...over,
})

function serve(over: Record<string, Route> = {}) {
  routes = {
    'GET /brand/me': { body: ME },
    'GET /brand/dashboard': { body: DASHBOARD },
    'GET /brand/deals': { body: [deal()] },
    'GET /brand/funding': { body: FUNDING },
    'GET /brand/statement': ({ url }) => ({ body: statement(Number(url.searchParams.get('deal_id'))) }),
    'GET /brand/deal-performance/42': { body: { performance: [] } },
    'GET /brand/optimize/42': { body: { recommendations: [], decline_reasons: [] } },
    'GET /brand/transactions': { body: [] },
    ...over,
  }
}

// =============================================================================
// PAGE HELPERS
// =============================================================================

const realLocation = Object.getOwnPropertyDescriptor(window, 'location')
function setLocation(href: string) {
  Object.defineProperty(window, 'location', { value: new URL(href), writable: true, configurable: true })
}
const PORTAL = 'https://groflo.test/brand/'
const CHECKOUT = 'https://checkout.stripe.test/pay/cs_1'

beforeEach(() => {
  requests = []
  serve()
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
  setLocation(PORTAL)
  window.sessionStorage.clear()
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})
afterAll(() => {
  if (realLocation) Object.defineProperty(window, 'location', realLocation)
})

async function signIn() {
  render(<Root />)
  await screen.findByRole('heading', { name: 'Dashboard' })
}

async function openDeal(title = "Sir Kensington's Classic Mayonnaise", product = 'Classic Mayonnaise') {
  fireEvent.click(screen.getByRole('button', { name: 'Deals' }))
  fireEvent.click(await screen.findByText(title))
  await screen.findByRole('heading', { level: 1, name: product })
  await screen.findByText('Statement')
}

async function openAddFunds(amount: string) {
  fireEvent.click(await screen.findByRole('button', { name: 'Add funds' }))
  fireEvent.change(screen.getByLabelText('Amount'), { target: { value: amount } })
}

// The value written beside a label in the funds strip or the results.
const figure = (label: string) => screen.getByText(label, { selector: 'span' }).nextElementSibling?.textContent
const result = (label: string) => screen.getByText(label, { selector: 'span' }).previousElementSibling?.textContent

// =============================================================================
// ADD FUNDS
// =============================================================================

describe('Add funds on a deal page', () => {
  it('pays exactly the amount typed, 100,000.00 as $100,000, and leaves for Checkout', async () => {
    serve({ 'POST /brand/deposit': { body: { checkout_url: CHECKOUT } } })
    await signIn()
    await openDeal()
    await openAddFunds('100,000.00')
    fireEvent.click(screen.getByRole('button', { name: 'Pay $100,000.00' }))

    await waitFor(() => expect(window.location.href).toBe(CHECKOUT))
    const [post] = sent('POST', '/brand/deposit')
    expect(post.body).toEqual({ amount_cents: 10_000_000, deal_id: 42 })
    expect(post.headers.get('Idempotency-Key')).toMatch(/\S{8,}/)
  })

  it('refuses an amount it cannot read exactly and sends nothing', async () => {
    await signIn()
    await openDeal()
    await openAddFunds('1,25')
    expect(screen.getByLabelText('Amount')).toHaveAttribute('aria-invalid', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Pay' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Enter an amount like 1250.00.')
    expect(sent('POST', '/brand/deposit')).toHaveLength(0)
  })

  it('states the $50 minimum and shows the server refusing less, staying on the page', async () => {
    serve({ 'POST /brand/deposit': { status: 400, body: { error: 'Minimum deposit is $50.00' } } })
    await signIn()
    await openDeal()
    await openAddFunds('49.99')
    expect(screen.getByText(/^Minimum \$50\.00\./)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Pay $49.99' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Minimum deposit is $50.00')
    expect(window.location.href).toBe(PORTAL)
    expect(screen.getByRole('button', { name: 'Pay $49.99' })).toBeEnabled()
  })

  it('sends one deposit at a time, however fast the form is submitted', async () => {
    const reply = deferred()
    serve({ 'POST /brand/deposit': () => reply.promise })
    await signIn()
    await openDeal()
    await openAddFunds('100.00')
    const form = screen.getByLabelText('Amount').closest('form')!
    act(() => {
      fireEvent.submit(form)
      fireEvent.submit(form)
    })
    expect(screen.getByRole('button', { name: 'Opening checkout...' })).toBeDisabled()
    expect(sent('POST', '/brand/deposit')).toHaveLength(1)

    await act(async () => reply.resolve({ body: { checkout_url: CHECKOUT } }))
    await waitFor(() => expect(window.location.href).toBe(CHECKOUT))
    expect(sent('POST', '/brand/deposit')).toHaveLength(1)
  })

  it('Cancel drops a deposit in flight: its Checkout page never opens', async () => {
    const reply = deferred()
    serve({ 'POST /brand/deposit': () => reply.promise })
    await signIn()
    await openDeal()
    await openAddFunds('100.00')
    fireEvent.click(screen.getByRole('button', { name: 'Pay $100.00' }))
    await waitFor(() => expect(sent('POST', '/brand/deposit')).toHaveLength(1))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByLabelText('Amount')).toBeNull()

    await act(async () => reply.resolve({ body: { checkout_url: CHECKOUT } }))
    await act(async () => { await new Promise(r => setTimeout(r, 20)) })
    expect(window.location.href).toBe(PORTAL)
  })

  it('reuses the Idempotency-Key after a remount for the same amount and deal, and not for another amount', async () => {
    serve({ 'POST /brand/deposit': { body: { checkout_url: CHECKOUT } } })
    const pay = async (amount: string, label: string) => {
      setLocation(PORTAL)
      await signIn()
      await openDeal()
      await openAddFunds(amount)
      fireEvent.click(screen.getByRole('button', { name: label }))
      await waitFor(() => expect(window.location.href).toBe(CHECKOUT))
      cleanup()
      const posts = sent('POST', '/brand/deposit')
      return posts[posts.length - 1].headers.get('Idempotency-Key')
    }

    const first = await pay('250.00', 'Pay $250.00')
    expect(await pay('250', 'Pay $250.00')).toBe(first)
    expect(await pay('300.00', 'Pay $300.00')).not.toBe(first)
  })

  it('a deposit the server credits in its reply says Payment received, and the next deposit is a new one', async () => {
    serve({ 'POST /brand/deposit': ({ body }) => ({ body: { message: 'Deposit processed', amount_cents: body?.amount_cents } }) })
    await signIn()
    await openDeal()
    const fundingLoads = sent('GET', '/brand/funding').length
    await openAddFunds('100.00')
    fireEvent.click(screen.getByRole('button', { name: 'Pay $100.00' }))

    expect(await screen.findByText('Payment received.')).toBeInTheDocument()
    expect(screen.getByText('$100.00 added to your funds.')).toBeInTheDocument()
    expect(sent('GET', '/brand/funding').length).toBeGreaterThan(fundingLoads)
    expect(screen.queryByLabelText('Amount')).toBeNull()

    // The same amount again is a second deposit, not a replay of the first.
    await openAddFunds('100.00')
    fireEvent.click(screen.getByRole('button', { name: 'Pay $100.00' }))
    await waitFor(() => expect(sent('POST', '/brand/deposit')).toHaveLength(2))
    const [a, b] = sent('POST', '/brand/deposit').map(r => r.headers.get('Idempotency-Key'))
    expect(b).not.toBe(a)
  })
})

describe('Payment received only on the server\'s word', () => {
  const returnFromCheckout = 'https://groflo.test/brand/?deposit=success&deal_id=42&attempt=att-1'

  it('says Confirming until the server reports the deposit credited, then stops asking', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let status = 'pending'
    serve({ 'GET /brand/deposit-status': () => ({ body: { status, amount_cents: 25000, deal_id: 42 } }) })
    setLocation(returnFromCheckout)
    render(<Root />)

    expect(await screen.findByText('Confirming your payment.')).toBeInTheDocument()
    await waitFor(() => expect(sent('GET', '/brand/deposit-status').length).toBeGreaterThan(0))
    expect(sent('GET', '/brand/deposit-status')[0].url.searchParams.get('key')).toBe('att-1')
    expect(screen.queryByText('Payment received.')).toBeNull()

    status = 'credited'
    await act(() => vi.advanceTimersByTimeAsync(3000))
    expect(await screen.findByText('Payment received.')).toBeInTheDocument()
    expect(screen.getByText('$250.00 added to your funds.')).toBeInTheDocument()

    const asked = sent('GET', '/brand/deposit-status').length
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(sent('GET', '/brand/deposit-status')).toHaveLength(asked)
  })

  it('says it is slow after two minutes unconfirmed, and still never Payment received', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    serve({ 'GET /brand/deposit-status': { body: { status: 'pending', amount_cents: 25000, deal_id: 42 } } })
    setLocation(returnFromCheckout)
    render(<Root />)
    expect(await screen.findByText('Confirming your payment.')).toBeInTheDocument()

    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(screen.getByText('This is taking longer than usual. Your funds update here once it clears.')).toBeInTheDocument()
    expect(screen.queryByText('Payment received.')).toBeNull()
  })

  it('forgets the finished attempt on return, so the next deposit gets a new key', async () => {
    window.sessionStorage.setItem('groflo_brand_deposit_attempt',
      JSON.stringify({ brand: '7', key: 'att-1', cents: 10000, dealId: 42, at: Date.now() }))
    serve({
      'GET /brand/deposit-status': { body: { status: 'pending', amount_cents: 10000, deal_id: 42 } },
      'POST /brand/deposit': { body: { checkout_url: CHECKOUT } },
    })
    setLocation(returnFromCheckout)
    render(<Root />)
    await screen.findByText('Confirming your payment.')
    await screen.findByText('Statement')

    await openAddFunds('100.00')
    fireEvent.click(screen.getByRole('button', { name: 'Pay $100.00' }))
    await waitFor(() => expect(sent('POST', '/brand/deposit')).toHaveLength(1))
    expect(sent('POST', '/brand/deposit')[0].headers.get('Idempotency-Key')).not.toBe('att-1')
  })
})

describe('Add Funds on the Billing page', () => {
  it('keeps Deposit off under the $50 minimum and sends whole dollars as cents', async () => {
    serve({ 'POST /brand/deposit': { body: { checkout_url: CHECKOUT } } })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Billing' }))
    fireEvent.click((await screen.findAllByRole('button', { name: 'Add Funds' }))[0])
    const amount = await screen.findByLabelText('Deposit Amount ($)')

    fireEvent.change(amount, { target: { value: '49' } })
    expect(screen.getByRole('button', { name: 'Deposit $49.00' })).toBeDisabled()
    fireEvent.change(amount, { target: { value: '50' } })
    fireEvent.click(screen.getByRole('button', { name: 'Deposit $50.00' }))

    await waitFor(() => expect(window.location.href).toBe(CHECKOUT))
    expect(sent('POST', '/brand/deposit')[0].body).toEqual({ amount_cents: 5000 })
  })

  // Regression: the field was read with parseInt, so 250.75 was charged as $250.00.
  it('pays the cents typed, never a rounded-down amount', async () => {
    serve({ 'POST /brand/deposit': { body: { checkout_url: CHECKOUT } } })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Billing' }))
    fireEvent.click((await screen.findAllByRole('button', { name: 'Add Funds' }))[0])
    fireEvent.change(await screen.findByLabelText('Deposit Amount ($)'), { target: { value: '250.75' } })
    fireEvent.click(screen.getByRole('button', { name: 'Deposit $250.75' }))

    await waitFor(() => expect(window.location.href).toBe(CHECKOUT))
    expect(sent('POST', '/brand/deposit')[0].body).toEqual({ amount_cents: 25075 })
  })
})

// =============================================================================
// SIGN-OUT AND THE SIGNED-IN BRAND
// =============================================================================

describe('Sign-out', () => {
  async function signOut() {
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Sign Out' }))
  }

  it('hides the account while the server ends the session', async () => {
    const reply = deferred()
    serve({ 'POST /brand/logout': () => reply.promise })
    await signOut()
    expect(screen.getByText('Signing out...')).toBeInTheDocument()
    expect(screen.queryByText('Acme Foods')).toBeNull()

    routes['GET /brand/me'] = SIGNED_OUT
    await act(async () => reply.resolve({ body: { message: 'Signed out' }, brand: null }))
    expect(await screen.findByRole('heading', { name: /Put your product on/ })).toBeInTheDocument()
  })

  it('keeps the portal locked with Try again when sign-out fails, and finishes on retry', async () => {
    serve({ 'POST /brand/logout': { status: 500, body: { error: 'Database is down' } } })
    await signOut()

    expect(await screen.findByText('We could not sign you out: Database is down')).toBeInTheDocument()
    expect(screen.getByText('Your account stays hidden until sign-out finishes.')).toBeInTheDocument()
    for (const shown of ['Acme Foods', 'pat@acme.test', '$200.00']) expect(screen.queryByText(shown)).toBeNull()
    expect(screen.queryByRole('navigation')).toBeNull()

    routes['POST /brand/logout'] = { body: { message: 'Signed out' }, brand: null }
    routes['GET /brand/me'] = SIGNED_OUT
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('heading', { name: /Put your product on/ })).toBeInTheDocument()
    expect(sent('POST', '/brand/logout')).toHaveLength(2)
  })

  it('treats a 401 on sign-out as signed out: the session was already gone', async () => {
    serve({ 'POST /brand/logout': SIGNED_OUT })
    routes['GET /brand/me'] = (() => { let n = 0; return () => (++n === 1 ? { body: ME } : SIGNED_OUT) })()
    await signOut()
    expect(await screen.findByRole('heading', { name: /Put your product on/ })).toBeInTheDocument()
  })
})

describe('The signed-in brand check', () => {
  const meOnceThenSignedOut = () => { let n = 0; return () => (++n === 1 ? { body: ME } : SIGNED_OUT) }

  it("drops a reply for another brand and starts over at sign-in, never showing that brand's data", async () => {
    serve({
      'GET /brand/me': meOnceThenSignedOut(),
      'GET /brand/dashboard': { body: { ...DASHBOARD, total_spent_cents: 123456 }, brand: '8' },
    })
    render(<Root />)

    expect(await screen.findByRole('heading', { name: 'Sign in to your account' })).toBeInTheDocument()
    expect(sent('GET', '/brand/dashboard')).toHaveLength(1)
    expect(screen.queryByText('$1,234.56')).toBeNull()
  })

  it('a 401 during the session returns to sign-in', async () => {
    serve({ 'GET /brand/me': meOnceThenSignedOut(), 'GET /brand/deals': SIGNED_OUT })
    render(<Root />)
    expect(await screen.findByRole('heading', { name: 'Sign in to your account' })).toBeInTheDocument()
  })
})

// Regression: an upload error was kept in state shown only on the sign-in form,
// so a refused logo failed in silence.
describe('Logo upload on the Account page', () => {
  async function upload(bytes: number) {
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Account' }))
    await screen.findByText('Acme Foods')
    const input = document.querySelector('input[type="file"]') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File([new Uint8Array(bytes)], 'logo.png', { type: 'image/png' })] } })
  }

  it('says a logo over 500KB is too big, and sends nothing', async () => {
    await upload(500 * 1024 + 1)
    expect(await screen.findByRole('alert')).toHaveTextContent('Logo must be under 500KB')
    expect(sent('POST', '/brand/logo')).toHaveLength(0)
  })

  it("shows the server's reason when it refuses a logo", async () => {
    serve({ 'POST /brand/logo': { status: 400, body: { error: 'Logo must be a PNG, JPEG, WebP or GIF image' } } })
    await upload(1024)
    expect(await screen.findByRole('alert')).toHaveTextContent('Logo must be a PNG, JPEG, WebP or GIF image')
  })
})

// =============================================================================
// THE DEAL PAGE
// =============================================================================

describe('Switching deals', () => {
  it('a late answer for the deal left behind never shows on the next one', async () => {
    const slowOptimize = deferred()
    const slowStatement = deferred()
    const mustard = deal({ id: 43, offer_brand: 'Acme', offer_product: 'Spicy Mustard', competitor_product: 'Grey Poupon' })
    serve({
      'GET /brand/deals': { body: [deal(), mustard] },
      'GET /brand/optimize/42': () => slowOptimize.promise,
      'GET /brand/deal-performance/43': { body: { performance: [] } },
      'GET /brand/optimize/43': { body: { recommendations: [{ title: 'Mustard tip', description: 'For the mustard deal', priority: 'low', action: '' }], decline_reasons: [] } },
      'GET /brand/statement': ({ url }) => (url.searchParams.get('deal_id') === '42'
        ? slowStatement.promise
        : { body: statement(43, { spent_cents: 333, lines: [line({ fee_cents: 150, held_cents: 400, change_cents: -550 })] }) }),
    })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Deals' }))
    fireEvent.click(await screen.findByText("Sir Kensington's Classic Mayonnaise"))
    await screen.findByRole('heading', { level: 1, name: 'Classic Mayonnaise' })
    fireEvent.click(screen.getByRole('button', { name: /Back/ }))
    await openDeal('Acme Spicy Mustard', 'Spicy Mustard')
    expect(await screen.findByText('Mustard tip')).toBeInTheDocument()
    expect(await screen.findByText(/This deal has spent \$3\.33/)).toBeInTheDocument()

    await act(async () => {
      slowOptimize.resolve({ body: { recommendations: [{ title: 'Mayonnaise tip', description: 'For the other deal', priority: 'high', action: '' }], decline_reasons: [] } })
      slowStatement.resolve({ body: statement(42, { spent_cents: 999, lines: [line({ kind: 'deposit', change_cents: 10000 })] }) })
    })
    expect(screen.queryByText('Mayonnaise tip')).toBeNull()
    expect(screen.getByText(/This deal has spent \$3\.33/)).toBeInTheDocument()
    expect(screen.getByText('Mustard tip')).toBeInTheDocument()
  })
})

describe('The deal page figures', () => {
  it("shows the server's funds as Added = Held + Spent + Left to spend, with no Owed when nothing is owed", async () => {
    await signIn()
    await openDeal()
    expect(figure('Added')).toBe('$200.00')
    expect(figure('Held for shoppers')).toBe('$12.00')
    expect(figure('Spent')).toBe('$7.50')
    expect(screen.getByText('$4.50 fees + $3.00 rebates')).toBeInTheDocument()
    expect(figure('Left to spend')).toBe('$180.50')
    expect(screen.queryByText('Owed')).toBeNull()
  })

  it('shows what is owed, and Left to spend below zero, when deposits do not cover the rebates', async () => {
    serve({ 'GET /brand/funding': { body: { ...FUNDING, spent_cents: 21050, rebates_paid_cents: 20600, available_cents: -300, owed_cents: 300 } } })
    await signIn()
    await openDeal()
    expect(figure('Left to spend')).toBe('−$3.00')
    expect(figure('Owed')).toBe('$3.00')
    expect(screen.getByText('Add funds to pay it')).toBeInTheDocument()
  })

  it('lists a released hold as a credit and an unpaid rebate as owed, ten lines until Show all', async () => {
    const lines = [
      line({ kind: 'released', acceptance_id: 85, held_cents: 400, released_cents: 400, change_cents: 400 }),
      line({ kind: 'paid', acceptance_id: 84, owed: true, paid_cents: 300, held_cents: 400, released_cents: 100, change_cents: 100 }),
      ...Array.from({ length: 9 }, (_, i) => line({ acceptance_id: 70 + i, fee_cents: 150, held_cents: 400, change_cents: -550 })),
    ]
    serve({ 'GET /brand/statement': { body: statement(42, { lines }) } })
    await signIn()
    await openDeal()

    const released = screen.getByText('Hold released').closest('tr')!
    expect(within(released).getByText('+$4.00')).toBeInTheDocument()
    const owed = screen.getByText('Rebate owed').closest('tr')!
    expect(owed).toHaveTextContent('Shopper paid once your funds cover it')
    expect(screen.getAllByText('Swap accepted')[0].closest('tr')).toHaveTextContent('−$5.50')

    const table = screen.getByRole('table')
    expect(within(table).getAllByRole('row')).toHaveLength(1 + 10)
    fireEvent.click(screen.getByRole('button', { name: 'Show all' }))
    expect(within(table).getAllByRole('row')).toHaveLength(1 + 11)
    expect(screen.queryByRole('button', { name: 'Show all' })).toBeNull()
  })

  it('counts proven purchases apart from paid rebates', async () => {
    await signIn()
    await openDeal()
    expect(result('Accepted')).toBe('94')
    expect(result('Proven by receipt')).toBe('30 (32%)')
    expect(result('Rebates paid')).toBe('28')
    expect(result('Cost per proven purchase')).toBe('$6.42')
  })

  it('counts what fully free swaps hold against the budget, not only what was spent', async () => {
    serve({ 'GET /brand/deals': { body: [deal({ daily_budget_cents: 10000, budget_spent_cents: 6000, budget_reserved_cents: 3500 })] } })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Deals' }))
    expect(await screen.findByText('95% used')).toBeInTheDocument()

    fireEvent.click(screen.getByText("Sir Kensington's Classic Mayonnaise"))
    await screen.findByText('Budget utilization')
    expect(screen.getByText('95%')).toBeInTheDocument()
    expect(screen.getByText('$5.00 remaining')).toBeInTheDocument()
    expect(screen.getByText('. Budget nearly used up.')).toBeInTheDocument()
  })

  it('a budget the server refuses keeps the editor open with its reason; an unreadable one is never sent', async () => {
    const floor = 'Budget must be at least $95.00: $60.00 already spent plus $35.00 held for swaps awaiting a receipt.'
    serve({ 'PUT /brand/deals/42': { status: 400, body: { error: floor } } })
    await signIn()
    await openDeal()
    const card = screen.getByText('Budget', { selector: 'div' }).parentElement!
    fireEvent.click(within(card).getByText('$100.00'))
    const input = within(card).getByRole('spinbutton')

    fireEvent.change(input, { target: { value: '12.345' } })
    fireEvent.click(within(card).getByRole('button', { name: 'Save' }))
    expect(within(card).getByRole('alert')).toHaveTextContent('Enter an amount like 1250.00.')
    expect(sent('PUT', '/brand/deals/42')).toHaveLength(0)

    fireEvent.change(input, { target: { value: '40' } })
    fireEvent.click(within(card).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(within(card).getByRole('alert')).toHaveTextContent(floor))
    expect(sent('PUT', '/brand/deals/42')[0].body).toEqual({ daily_budget_cents: 4000 })
    expect(within(card).getByRole('spinbutton')).toBeInTheDocument()
  })

  it('Pause new swaps sends one change and stays busy until the deal is reloaded', async () => {
    const put = deferred()
    serve({ 'PUT /brand/deals/42': () => put.promise })
    await signIn()
    await openDeal()
    const pause = screen.getByRole('button', { name: 'Pause new swaps' })
    act(() => {
      fireEvent.click(pause)
      fireEvent.click(pause)
    })
    expect(pause).toBeDisabled()
    expect(sent('PUT', '/brand/deals/42')).toHaveLength(1)
    expect(sent('PUT', '/brand/deals/42')[0].body).toEqual({ status: 'paused' })

    routes['GET /brand/deals'] = { body: [deal({ status: 'paused' })] }
    await act(async () => put.resolve({ body: { message: 'Deal updated' } }))
    expect(await screen.findByRole('button', { name: 'Resume' })).toBeEnabled()
    expect(screen.getByText('Shoppers who already swapped still get paid.')).toBeInTheDocument()
  })
})

describe('Billing history', () => {
  it('adds deposits and released holds, and takes fees and holds', async () => {
    serve({
      'GET /brand/transactions': {
        body: [
          { id: 4, type: 'hold_release', amount_cents: 400, description: 'Hold released', stripe_id: '', created_at: '2026-12-12T10:00:00Z' },
          { id: 3, type: 'rebate_hold', amount_cents: 400, description: 'Rebate held', stripe_id: '', created_at: '2026-12-11T10:00:00Z' },
          { id: 2, type: 'swap_fee', amount_cents: 150, description: 'Swap fee', stripe_id: '', created_at: '2026-12-11T10:00:00Z' },
          { id: 1, type: 'deposit', amount_cents: 10000, description: 'Deposit', stripe_id: 'pi_1', created_at: '2026-12-10T10:00:00Z' },
        ],
      },
    })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Billing' }))
    const row = async (type: string) => (await screen.findByText(type)).closest('tr')!
    expect(await row('hold_release')).toHaveTextContent('+$4.00')
    expect(await row('rebate_hold')).toHaveTextContent('-$4.00')
    expect(await row('swap_fee')).toHaveTextContent('-$1.50')
    expect(await row('deposit')).toHaveTextContent('+$100.00')
  })
})

// =============================================================================
// COUNTS UNDER 5 SHOPPERS
// =============================================================================

describe('Counts the server withholds under 5 shoppers', () => {
  it('the dashboard says Fewer than 5 for each one, never a number', async () => {
    serve({
      'GET /brand/dashboard': {
        body: {
          ...DASHBOARD, total_swaps: null, total_accepted: null, total_declined: null, accept_rate: null,
          verified_purchases: null, pending_claims: null, purchase_rate: null,
          daily: [{ date: '2026-12-10', offered: null, accepted: null }, { date: '2026-12-11', offered: 9, accepted: null }],
        },
      },
    })
    await signIn()

    expect(screen.getAllByText('Fewer than 5')).toHaveLength(3) // offered, accepted, purchased
    expect(screen.getByText(/^Accept rate:/)).toHaveTextContent('Accept rate: Fewer than 5 shoppers')
    expect(screen.getByText(/^Purchase rate:/)).toHaveTextContent('Purchase rate: Fewer than 5 shoppers')
    expect(screen.getByText(/^Pending claims:/)).toHaveTextContent('Pending claims: Fewer than 5')
    expect(screen.getByTitle('2026-12-10: Fewer than 5 offered, Fewer than 5 accepted')).toBeInTheDocument()
    expect(screen.getByTitle('2026-12-11: 9 offered, Fewer than 5 accepted')).toBeInTheDocument()
    expect(screen.getAllByText('Fewer than 5 shoppers').length).toBeGreaterThanOrEqual(2) // the Accept Rate card and the chart key
  })

  it('the deals list says Fewer than 5 for each withheld count', async () => {
    serve({ 'GET /brand/deals': { body: [deal({ offered: null, accepted: null, declined: null, accept_rate: null })] } })
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Deals' }))
    for (const shown of ['Offered: Fewer than 5', 'Accepted: Fewer than 5', 'Declined: Fewer than 5', 'Rate: Fewer than 5 shoppers']) {
      expect(await screen.findByText(shown)).toBeInTheDocument()
    }
  })

  it('a withheld decline reason says Fewer than 5 and draws no bar whose length would tell', async () => {
    serve({
      'GET /brand/optimize/42': {
        body: { recommendations: [], decline_reasons: [{ reason: 'too_expensive', count: 12 }, { reason: 'prefer_brand', count: null }] },
      },
    })
    await signIn()
    await openDeal()
    const track = (reason: string) => screen.getByText(reason).nextElementSibling!
    expect(await screen.findByText('prefer brand')).toBeInTheDocument()
    expect(track('prefer brand').childElementCount).toBe(0)
    expect(track('too expensive').childElementCount).toBe(1)
    const row = (reason: string) => screen.getByText(reason).parentElement!.parentElement!
    expect(row('prefer brand')).toHaveTextContent('Fewer than 5')
    expect(row('too expensive')).toHaveTextContent('12')
  })
})

// =============================================================================
// CREATE A DEAL
// =============================================================================

describe('Create a deal', () => {
  async function fillDeal(budget: string) {
    await signIn()
    fireEvent.click(screen.getByRole('button', { name: 'Create New Deal' }))
    fireEvent.change(await screen.findByLabelText('Competitor Product'), { target: { value: 'Heinz Ketchup' } })
    fireEvent.change(screen.getByLabelText('Your Brand'), { target: { value: 'Acme' } })
    fireEvent.change(screen.getByLabelText('Your Product'), { target: { value: 'Ketchup' } })
    fireEvent.change(screen.getByLabelText('Total Budget ($)'), { target: { value: budget } })
    fireEvent.click(screen.getByRole('button', { name: 'Create Deal' }))
  }

  it('reads each dollar field exactly: a 1,000.00 budget is $1,000', async () => {
    serve({ 'POST /brand/deals': { body: { id: 44 } } })
    await fillDeal('1,000.00')
    await waitFor(() => expect(sent('POST', '/brand/deals')).toHaveLength(1))
    expect(sent('POST', '/brand/deals')[0].body).toMatchObject({
      discount_cents: 150, daily_budget_cents: 100000, offer_price_cents: 0, competitor_price_cents: 0, max_rebate_cents: 0,
    })
  })

  it('refuses a budget it cannot read exactly and sends nothing', async () => {
    await fillDeal('1,00.00')
    expect(await screen.findByText('Total Budget: Enter an amount like 1250.00.')).toBeInTheDocument()
    expect(sent('POST', '/brand/deals')).toHaveLength(0)
  })
})

// =============================================================================
// DASHBOARD WINDOW
// =============================================================================

// The server takes only these windows (security review 2026-12-14: arbitrary
// windows let one day be subtracted out under the five-shopper floor).
describe('Dashboard window', () => {
  it('offers only 7, 30 and 90 days, and asks for nothing else', async () => {
    await signIn()
    expect(screen.queryByRole('button', { name: '14d' })).toBeNull()
    for (const d of ['7d', '30d', '90d']) fireEvent.click(screen.getByRole('button', { name: d }))
    await waitFor(() => expect(sent('GET', '/brand/dashboard').map(r => r.url.searchParams.get('days'))).toEqual(expect.arrayContaining(['7', '30', '90'])))
    for (const r of sent('GET', '/brand/dashboard')) expect(['7', '30', '90']).toContain(r.url.searchParams.get('days'))
  })
})
