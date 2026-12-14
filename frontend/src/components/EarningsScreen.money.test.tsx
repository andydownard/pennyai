// The Balance page shows the server's money as the server states it: each
// rebate's state and dates, and totals that are never summed on the page. Cash
// out goes out once, asks for the Venmo username once, reloads on a conflict,
// and says Sending, never Paid, until the server confirms. A receipt uploaded
// from a row is claimed only when the server's row has it, and a refusal is said.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'

vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI, fetchAction, type ActionResult } from '../api'
import { EarningsScreen } from './EarningsScreen'

// A busy machine can stretch a render past vitest's default 5s.
vi.setConfig({ testTimeout: 20_000 })

const DEC12 = '2026-12-12T12:00:00Z'
const DEC15 = '2026-12-15T12:00:00Z'
const DEC19 = '2026-12-19T12:00:00Z'
const DEC22 = '2026-12-22T12:00:00Z'
/** A date as the page words it, in whatever locale the test runs in. */
const day = (iso: string) => new Date(iso).toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' })

/** The status the server stores for a rebate in each state it reports. */
const STATUS: Record<string, string> = { needs_receipt: 'pending_purchase', checked: 'verified', available: 'verified', sending: 'issued', paid: 'paid' }

const row = (id: number, state: string | undefined, cents: number, extra: Record<string, unknown> = {}) => ({
  id, offer_brand: 'Kroger', offer_product: `eggs ${id}`, competitor_product: '', original_item_name: 'eggs',
  amount_cents: cents, status: state ? STATUS[state] : 'pending', state, created_at: '2026-11-03 10:00:00',
  attachment_path: '', available_on: '', receipt_due: '', paid_at: '', sent_to: '', ...extra,
})

const balance = (over: Record<string, unknown>) => ({
  transactions: [], total_cents: 0, available_cents: 0, coming_cents: 0, needs_receipt_cents: 0, sending_cents: 0,
  paid_cents: 0, venmo_username: '', last_payout: null, celebrate: null, cashout_enabled: true, failed_payouts: [], ...over,
})

/** What GET /api/earnings answers now. A test changes it to play the server's next state. */
let server: Record<string, unknown> | null

function open(first: Record<string, unknown>, props: Record<string, unknown> = {}) {
  server = balance(first)
  return render(<EarningsScreen onBack={vi.fn()} {...props} />)
}

/** Hold the next action request open; the returned function answers it. */
function holdAction() {
  let answer!: (r: ActionResult) => void
  vi.mocked(fetchAction).mockImplementationOnce(() => new Promise<ActionResult>(resolve => { answer = resolve }))
  return (r: ActionResult) => answer(r)
}

const sentTo = (url: string) => vi.mocked(fetchAction).mock.calls.filter(c => c[0] === url)
const cashOuts = () => sentTo('/api/earnings/cashout').map(c => JSON.parse(c[1]!.body as string))
const total = (amount: string) => screen.findByText(amount, { selector: '[data-total]' })

beforeEach(() => {
  server = null
  vi.mocked(fetchAPI).mockReset()
  vi.mocked(fetchAPI).mockImplementation((async () => server) as never)
  vi.mocked(fetchAction).mockReset()
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
})

describe('Balance rows: each rebate as the server sends it', () => {
  const states = [
    { state: 'needs_receipt', extra: { receipt_due: DEC19 }, amount: 'Up to $0.80', badge: 'Coming',
      line: `Needs a receipt by ${day(DEC19)}`, next: `Add your receipt so Penny can check it by ${day(DEC19)}.` },
    { state: 'checked', extra: { available_on: DEC19 }, amount: '$0.80', badge: 'Coming',
      line: `Checked · Available ${day(DEC19)}`, next: `Penny checked your receipt. It moves to your balance on ${day(DEC19)}.` },
    { state: 'available', extra: {}, amount: '$0.80', badge: 'Available',
      line: 'Ready to send', next: 'Ready to send to your Venmo.' },
    { state: 'sending', extra: { sent_to: 'alexm' }, amount: '$0.80', badge: 'Sending',
      line: 'Sending to @alexm', next: 'Sending to @alexm. It shows as Paid once Venmo confirms.' },
    { state: 'paid', extra: { sent_to: 'alexm', paid_at: DEC12 }, amount: '$0.80', badge: 'Paid',
      line: `${day(DEC12)} · Sent to @alexm`, next: `Sent to @alexm on ${day(DEC12)}.` },
  ]

  it.each(states)('a $state rebate shows its amount, label, line and next step', async ({ state, extra, amount, badge, line, next }) => {
    open({ transactions: [row(1, state, 80, extra)] })
    const rebate = await screen.findByRole('button', { name: `Kroger eggs 1, ${amount}, ${badge}` })
    expect(within(rebate).getByText(amount)).toBeInTheDocument()
    expect(within(rebate).getByText(badge)).toBeInTheDocument()
    expect(within(rebate).getByText(line)).toBeInTheDocument()
    // Paid is said of a paid rebate only.
    expect(within(rebate).queryByText('Paid') !== null).toBe(state === 'paid')

    fireEvent.click(rebate)
    const sheet = screen.getByRole('dialog', { name: 'Kroger eggs 1' })
    expect(within(sheet).getByText(next)).toBeInTheDocument()
    expect(within(sheet).getByText(badge)).toBeInTheDocument()
  })

  it('an answer with no state still shows a payout in progress as Sending, never Paid', async () => {
    open({ transactions: [row(1, undefined, 400, { status: 'issued' })] })
    expect(await screen.findByRole('button', { name: 'Kroger eggs 1, $4.00, Sending' })).toBeInTheDocument()
    expect(screen.queryByText('Paid')).not.toBeInTheDocument()
  })
})

describe('Balance totals are the server\'s', () => {
  it('shows the server\'s totals, not sums of the rows listed, and cashes out that amount', async () => {
    // The server's totals cover every rebate; the list is capped, so the two can differ.
    open({
      transactions: [row(1, 'available', 400), row(2, 'needs_receipt', 80), row(3, 'sending', 100), row(4, 'paid', 50)],
      available_cents: 1250, coming_cents: 930, needs_receipt_cents: 80, sending_cents: 300, paid_cents: 2000, venmo_username: 'alexm',
    })
    expect(await total('$12.50')).toBeInTheDocument()
    expect(screen.getByText('Up to $9.30 coming.')).toBeInTheDocument()
    expect(screen.getByText('Sending $3.00 to @alexm.')).toBeInTheDocument()
    expect(screen.getByText('Paid so far $20.00')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Send $12.50 to @alexm' }))
    await waitFor(() => expect(cashOuts()).toHaveLength(1))
    expect(cashOuts()[0].expected_total_cents).toBe(1250)
  })

  it('names the nearest receipt deadline when several rebates need one', async () => {
    const onViewReceipts = vi.fn()
    open({
      transactions: [row(1, 'needs_receipt', 80, { receipt_due: DEC19 }), row(2, 'needs_receipt', 150, { receipt_due: DEC15 }), row(3, 'needs_receipt', 60, { receipt_due: DEC22 })],
      coming_cents: 290, needs_receipt_cents: 290,
    }, { onViewReceipts })
    expect(await screen.findByText('Up to $2.90 coming.')).toBeInTheDocument()
    expect(screen.getByText(`Add your receipt by ${day(DEC15)}.`)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Add receipt' }))
    expect(onViewReceipts).toHaveBeenCalledTimes(1)
  })

  it('when every coming rebate is checked, it asks for nothing and names the first date money lands', async () => {
    open({
      transactions: [row(1, 'checked', 349, { available_on: DEC22 }), row(2, 'checked', 200, { available_on: DEC19 })],
      coming_cents: 549,
    }, { onViewReceipts: vi.fn() })
    expect(await screen.findByText('$5.49 coming.')).toBeInTheDocument()
    expect(screen.getByText(`Penny checked your receipt. It moves to your balance on ${day(DEC19)}.`)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add receipt' })).not.toBeInTheDocument()
  })

  // Owner decision 2026-12-13: while Penny is still reading the receipt, the card
  // must not say she has checked it.
  it('while a receipt is still being checked, it says Penny is checking it, not that she checked it', async () => {
    open({ transactions: [row(1, 'checking', 200)], coming_cents: 200 }, { onViewReceipts: vi.fn() })
    expect(await screen.findByText('$2.00 coming.')).toBeInTheDocument()
    expect(screen.getByText('Penny is checking your receipt. No action needed.')).toBeInTheDocument()
    expect(screen.queryByText(/Penny checked your receipt/)).not.toBeInTheDocument()
  })

  it('a balance that cannot load shows no number, and Try again loads it', async () => {
    render(<EarningsScreen onBack={vi.fn()} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Penny couldn\'t load your balance.')
    expect(document.body.textContent).not.toMatch(/\$\d/)

    server = balance({ transactions: [row(1, 'available', 400)], available_cents: 400 })
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await total('$4.00')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('with no rebates yet it shows no balance and points to the list', async () => {
    const onGoToList = vi.fn()
    open({}, { onGoToList })
    expect(await screen.findByText('Try a deal and get paid.')).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/\$\d/)
    fireEvent.click(screen.getByRole('button', { name: 'Go to my list' }))
    expect(onGoToList).toHaveBeenCalledTimes(1)
  })
})

describe('Balance cash out', () => {
  const ready = (over: Record<string, unknown> = {}) => ({ transactions: [row(1, 'available', 400)], available_cents: 400, ...over })
  const sendingNow = { transactions: [row(1, 'sending', 400, { sent_to: 'alexm' })], sending_cents: 400, venmo_username: 'alexm',
    last_payout: { payout_id: 9, status: 'sending', amount_cents: 400, venmo_username: 'alexm' } }

  it('the first cash out asks for the username once, then shows the server\'s Sending state, never Paid', async () => {
    open(ready())
    fireEvent.click(await screen.findByRole('button', { name: 'Cash out $4.00' }))
    const sheet = screen.getByRole('dialog', { name: 'Where should we send it?' })
    fireEvent.change(within(sheet).getByLabelText('Your Venmo username'), { target: { value: 'alexm' } })
    server = balance(sendingNow)
    fireEvent.click(within(sheet).getByRole('button', { name: 'Send $4.00' }))

    expect(await screen.findByText('Sending $4.00 to @alexm.')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(await total('$0.00')).toBeInTheDocument()
    expect(screen.queryByText('Paid')).not.toBeInTheDocument()
    expect(screen.queryByText(/is in Venmo/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Cash out|Send \$/ })).not.toBeInTheDocument()
    expect(cashOuts()).toHaveLength(1)
  })

  it('after the server answers, the next cash out is a new attempt for the new balance, and does not ask again', async () => {
    open(ready({ venmo_username: 'alexm' }))
    // More money came due while the first payout was made.
    server = balance({ ...sendingNow, transactions: [row(1, 'sending', 400, { sent_to: 'alexm' }), row(2, 'available', 250)], available_cents: 250 })
    fireEvent.click(await screen.findByRole('button', { name: 'Send $4.00 to @alexm' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Send $2.50 to @alexm' }))
    await waitFor(() => expect(cashOuts()).toHaveLength(2))

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    const [first, second] = cashOuts()
    expect(first).toEqual({ confirm_venmo_username: 'alexm', expected_total_cents: 400, idempotency_key: expect.any(String) })
    expect(second).toEqual({ confirm_venmo_username: 'alexm', expected_total_cents: 250, idempotency_key: expect.any(String) })
    expect(second.idempotency_key).not.toBe(first.idempotency_key)
  })

  it('a conflict (409) shows the server\'s words and the balance it reloaded, and the next tap asks for that amount', async () => {
    open(ready({ venmo_username: 'alexm' }))
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 409, error: 'Your balance changed. Check it and try again.' })
    server = balance({ transactions: [row(1, 'available', 250)], available_cents: 250, venmo_username: 'alexm' })
    fireEvent.click(await screen.findByRole('button', { name: 'Send $4.00 to @alexm' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Your balance changed. Check it and try again.')
    expect(await total('$2.50')).toBeInTheDocument()
    expect(screen.queryByText(/^Sending/)).not.toBeInTheDocument()
    expect(screen.queryByText('Paid')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Send $2.50 to @alexm' }))
    await waitFor(() => expect(cashOuts()).toHaveLength(2))
    expect(cashOuts()[1].expected_total_cents).toBe(250)
  })

  it('while a cash out is on its way the button is inactive and a second tap sends nothing', async () => {
    open(ready({ venmo_username: 'alexm' }))
    const answer = holdAction()
    fireEvent.click(await screen.findByRole('button', { name: 'Send $4.00 to @alexm' }))
    const busy = await screen.findByRole('button', { name: 'Sending...' })
    expect(busy).toBeDisabled()
    fireEvent.click(busy)
    expect(cashOuts()).toHaveLength(1)

    answer({ ok: false, status: 500, error: 'Cash out failed' })
    expect(await screen.findByRole('button', { name: 'Send $4.00 to @alexm' })).toBeEnabled()
    expect(cashOuts()).toHaveLength(1)
  })

  it('a second tap on the row\'s own cash button sends nothing more', async () => {
    open(ready({ venmo_username: 'alexm' }))
    holdAction()
    fireEvent.click(await screen.findByRole('button', { name: 'Kroger eggs 1, $4.00, Available' }))
    const inSheet = within(screen.getByRole('dialog', { name: 'Kroger eggs 1' })).getByRole('button', { name: 'Send $4.00 to @alexm' })
    fireEvent.click(inSheet)
    await screen.findByRole('button', { name: 'Sending...' })
    fireEvent.click(inSheet)
    expect(cashOuts()).toHaveLength(1)
  })

  it('Send in the username sheet goes inactive while it sends, so the first payout starts once', async () => {
    open(ready())
    holdAction()
    fireEvent.click(await screen.findByRole('button', { name: 'Cash out $4.00' }))
    const sheet = screen.getByRole('dialog', { name: 'Where should we send it?' })
    fireEvent.change(within(sheet).getByLabelText('Your Venmo username'), { target: { value: 'alexm' } })
    fireEvent.click(within(sheet).getByRole('button', { name: 'Send $4.00' }))
    const busy = await within(sheet).findByRole('button', { name: 'Sending...' })
    expect(busy).toBeDisabled()
    fireEvent.click(busy)
    expect(cashOuts()).toHaveLength(1)
  })

  it.each([
    ['the Escape key', () => fireEvent.keyDown(window, { key: 'Escape' })],
    ['the Close button', () => fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Close' }))],
  ])('backing out of the username sheet with %s sends nothing', async (_way, backOut) => {
    open(ready())
    fireEvent.click(await screen.findByRole('button', { name: 'Cash out $4.00' }))
    fireEvent.change(screen.getByLabelText('Your Venmo username'), { target: { value: 'alexm' } })
    backOut()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(fetchAction).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Cash out $4.00' })).toBeEnabled()
  })

  it('Change: a refused username shows the server\'s words and keeps the sheet open', async () => {
    open(ready({ venmo_username: 'alexm' }))
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 400, error: 'Use your Venmo username, not a phone number.' })
    fireEvent.click(await screen.findByRole('button', { name: 'Change Venmo username' }))
    const sheet = screen.getByRole('dialog', { name: 'Where should we send it?' })
    fireEvent.change(within(sheet).getByLabelText('Your Venmo username'), { target: { value: '5551234567' } })
    fireEvent.click(within(sheet).getByRole('button', { name: 'Save' }))
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Use your Venmo username, not a phone number.')
    expect(within(sheet).getByRole('button', { name: 'Save' })).toBeEnabled()
    expect(screen.getByText('Goes to @alexm on Venmo.')).toBeInTheDocument()
  })

  it('Change: a saved username closes the sheet and shows what the server now has', async () => {
    open(ready({ venmo_username: 'alexm' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Change Venmo username' }))
    const sheet = screen.getByRole('dialog', { name: 'Where should we send it?' })
    fireEvent.change(within(sheet).getByLabelText('Your Venmo username'), { target: { value: 'Alex-New' } })
    // The server keeps its own spelling of the username.
    server = balance(ready({ venmo_username: 'alex-new' }))
    fireEvent.click(within(sheet).getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('button', { name: 'Send $4.00 to @alex-new' })).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(sentTo('/api/earnings/cashout')).toHaveLength(0)
  })
})

describe('Balance receipt upload from a row', () => {
  const UPLOAD = '/api/earnings/1/upload'
  const photo = new File(['receipt'], 'receipt.jpg', { type: 'image/jpeg' })
  const needsReceipt = (attachment = '') => ({
    transactions: [row(1, 'needs_receipt', 80, { attachment_path: attachment }), row(2, 'needs_receipt', 60)],
    coming_cents: 140, needs_receipt_cents: 140,
  })

  /** Open a rebate's sheet from its row. */
  async function sheetFor(id: number, amount: string) {
    fireEvent.click(await screen.findByRole('button', { name: `Kroger eggs ${id}, Up to ${amount}, Coming` }))
    return screen.getByRole('dialog', { name: `Kroger eggs ${id}` })
  }
  /** Tap "Upload receipt" and choose the photo, as the file picker would. */
  function choosePhoto(sheet: HTMLElement) {
    fireEvent.click(within(sheet).getByRole('button', { name: 'Upload receipt' }))
    fireEvent.change(screen.getByLabelText('Upload receipt image or PDF'), { target: { files: [photo] } })
  }

  it('sends the photo once for that rebate, and says Receipt uploaded only when the server\'s row has it', async () => {
    open(needsReceipt())
    const sheet = await sheetFor(1, '$0.80')
    const answer = holdAction()
    choosePhoto(sheet)
    expect(await within(sheet).findByRole('button', { name: 'Uploading...' })).toBeDisabled()
    expect(within(sheet).queryByText('Receipt uploaded')).not.toBeInTheDocument()

    server = balance(needsReceipt('uploads/rebate_1.jpg'))
    answer({ ok: true, status: 200 })
    expect(await within(sheet).findByText('Receipt uploaded')).toBeInTheDocument()
    expect(within(sheet).queryByRole('button', { name: /Upload/ })).not.toBeInTheDocument()
    expect(sentTo(UPLOAD)).toHaveLength(1)
    const init = sentTo(UPLOAD)[0][1]!
    expect(init.method).toBe('POST')
    expect((init.body as FormData).get('file')).toBe(photo)
  })

  it('a refused upload shows the server\'s words on that rebate only, claims nothing, and the next try sends exactly one more', async () => {
    open(needsReceipt())
    let sheet = await sheetFor(1, '$0.80')
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 400, error: 'Invalid file type. Must be image or PDF.' })
    choosePhoto(sheet)
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Invalid file type. Must be image or PDF.')
    expect(within(sheet).queryByText('Receipt uploaded')).not.toBeInTheDocument()
    expect(within(sheet).getByRole('button', { name: 'Upload receipt' })).toBeEnabled()
    expect(sentTo(UPLOAD)).toHaveLength(1)

    fireEvent.click(within(sheet).getByRole('button', { name: 'Close' }))
    const other = await sheetFor(2, '$0.60')
    expect(within(other).queryByRole('alert')).not.toBeInTheDocument()
    fireEvent.click(within(other).getByRole('button', { name: 'Close' }))

    sheet = await sheetFor(1, '$0.80')
    server = balance(needsReceipt('uploads/rebate_1.jpg'))
    choosePhoto(sheet)
    expect(await within(sheet).findByText('Receipt uploaded')).toBeInTheDocument()
    expect(within(sheet).queryByRole('alert')).not.toBeInTheDocument()
    expect(sentTo(UPLOAD)).toHaveLength(2)
  })
})
