// The Balance page (build requirement 3). The server owns every number and
// state; the page shows Available as the one action, Coming (needs receipt /
// checked), Sending and Paid. The first Cash out asks for the Venmo username
// once; Paid and Penny's line appear only after a confirmed transfer.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'

vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI, fetchAction } from '../api'
import { EarningsScreen } from './EarningsScreen'

const tx = (id: number, state: string, cents: number, extra: Record<string, unknown> = {}) => ({
  id, offer_brand: 'Kroger', offer_product: `eggs ${id}`, competitor_product: '', original_item_name: 'eggs',
  amount_cents: cents, status: state === 'paid' ? 'paid' : state === 'sending' ? 'issued' : 'pending', state,
  created_at: '2026-11-03 10:00:00', attachment_path: '', available_on: '', receipt_due: '', paid_at: '', sent_to: '',
  ...extra,
})

const base = {
  total_cents: 0, available_cents: 0, coming_cents: 0, needs_receipt_cents: 0, sending_cents: 0, paid_cents: 0,
  pending_cents: 0, venmo_username: '', last_payout: null, celebrate: null, cashout_enabled: true, failed_payouts: [],
}

function load(payload: Record<string, unknown>, props: Record<string, unknown> = {}) {
  vi.mocked(fetchAPI).mockResolvedValue({ ...base, ...payload } as never)
  return render(<EarningsScreen onBack={vi.fn()} {...props} />)
}

describe('EarningsScreen (Balance)', () => {
  beforeEach(() => {
    vi.mocked(fetchAPI).mockReset()
    vi.mocked(fetchAction).mockReset()
    vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
  })

  it('shows the available balance as the hero and labels money Coming, Available and Paid, never Pending', async () => {
    load({ transactions: [tx(1, 'needs_receipt', 40), tx(2, 'available', 400), tx(3, 'paid', 50)], available_cents: 400, coming_cents: 40, needs_receipt_cents: 40, paid_cents: 50 })
    const total = await screen.findByText('$4.00', { selector: '[data-total]' })
    expect(total).toHaveStyle({ color: 'var(--brand)' })
    expect(screen.getByText('Available balance')).toBeInTheDocument()
    expect(screen.getAllByText('Coming').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Available').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Paid').length).toBeGreaterThan(0)
    expect(screen.queryByText('Pending')).not.toBeInTheDocument()
    expect(screen.getByText('Up to $0.40 coming.')).toBeInTheDocument()
  })

  it('shows a payout in progress as Sending, not Paid', async () => {
    load({ transactions: [tx(1, 'sending', 400, { sent_to: 'alexm' })], sending_cents: 400, venmo_username: 'alexm',
      last_payout: { payout_id: 9, status: 'sending', amount_cents: 400, venmo_username: 'alexm' } })
    expect(await screen.findByText('Sending $4.00 to @alexm.')).toBeInTheDocument()
    expect(screen.queryByText('Paid')).not.toBeInTheDocument()
    expect(screen.getByText('It shows as Paid once Venmo confirms.')).toBeInTheDocument()
    expect(screen.queryByText(/is in Venmo/)).not.toBeInTheDocument()
  })

  it('asks for the Venmo username at the first cash out, then sends', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400 })
    fireEvent.click(await screen.findByRole('button', { name: 'Cash out $4.00' }))
    const dialog = screen.getByRole('dialog', { name: 'Where should we send it?' })
    const send = within(dialog).getByRole('button', { name: 'Send $4.00' })
    expect(send).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Your Venmo username'), { target: { value: 'alexm' } })
    fireEvent.click(send)
    await waitFor(() => expect(fetchAction).toHaveBeenCalledWith('/api/earnings/cashout', expect.objectContaining({ method: 'POST' })))
    const body = JSON.parse(vi.mocked(fetchAction).mock.calls[0][1]!.body as string)
    expect(body).toEqual({ venmo_username: 'alexm', expected_total_cents: 400, idempotency_key: expect.any(String) })
    expect(body.idempotency_key.length).toBeGreaterThanOrEqual(8)
  })

  it('skips the question once a username is saved', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400, venmo_username: 'alexm' })
    fireEvent.click(await screen.findByRole('button', { name: 'Send $4.00 to @alexm' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(fetchAction).toHaveBeenCalled())
    const body = JSON.parse(vi.mocked(fetchAction).mock.calls[0][1]!.body as string)
    expect(body).toEqual({ confirm_venmo_username: 'alexm', expected_total_cents: 400, idempotency_key: expect.any(String) })
  })

  it('reuses the attempt key after a network error', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400, venmo_username: 'alexm' })
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 0, error: 'Network error' })
    const btn = await screen.findByRole('button', { name: 'Send $4.00 to @alexm' })
    fireEvent.click(btn)
    await waitFor(() => expect(fetchAction).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(btn).not.toBeDisabled())
    fireEvent.click(btn)
    await waitFor(() => expect(fetchAction).toHaveBeenCalledTimes(2))
    const key = (i: number) => JSON.parse(vi.mocked(fetchAction).mock.calls[i][1]!.body as string).idempotency_key
    expect(key(1)).toBe(key(0))
  })

  it('shows the server refusal of a bad username in the sheet', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400 })
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 400, error: 'Not a phone number.' })
    fireEvent.click(await screen.findByRole('button', { name: 'Cash out $4.00' }))
    const dialog = screen.getByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Your Venmo username'), { target: { value: '5551234567' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Send $4.00' }))
    expect(await within(dialog).findByText('Not a phone number.')).toBeInTheDocument()
  })

  it('shows every failed payout, even when a newer one is still sending, and offers to fix the username', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400, venmo_username: 'alex-morgn',
      last_payout: { payout_id: 5, status: 'sending', amount_cents: 100, venmo_username: 'alex-morgn' },
      failed_payouts: [
        { payout_id: 3, status: 'failed', amount_cents: 250, venmo_username: 'alex-morgn' },
        { payout_id: 4, status: 'failed', amount_cents: 150, venmo_username: 'alex-morgn' },
      ] })
    expect(await screen.findByText("Venmo couldn't send $2.50 to @alex-morgn.")).toBeInTheDocument()
    expect(screen.getByText("Venmo couldn't send $1.50 to @alex-morgn.")).toBeInTheDocument()
    expect(screen.getByText('Your $4.00 is back in your balance. Fix the username and we send it again.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Fix Venmo username' }))
    expect(screen.getByRole('dialog', { name: 'Where should we send it?' })).toBeInTheDocument()
    expect(screen.getByLabelText('Your Venmo username')).toHaveValue('alex-morgn')
  })

  it('Penny says the money is in Venmo once, only for a confirmed payout', async () => {
    load({ transactions: [tx(1, 'paid', 400, { sent_to: 'alexm' })], paid_cents: 400,
      celebrate: { payout_id: 7, status: 'paid', amount_cents: 400, venmo_username: 'alexm' } })
    expect(await screen.findByText('Your $4.00 is in Venmo.')).toBeInTheDocument()
    await waitFor(() => expect(fetchAction).toHaveBeenCalledWith('/api/earnings/payouts/7/seen', { method: 'POST' }))
    expect(fetchAction).toHaveBeenCalledTimes(1)
  })

  it('says nothing about Venmo for a paid row without a confirmation to celebrate', async () => {
    load({ transactions: [tx(1, 'paid', 400)], paid_cents: 400 })
    await screen.findByText('Paid so far $4.00')
    expect(screen.queryByText(/is in Venmo/)).not.toBeInTheDocument()
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('opens a row with one next step for its state', async () => {
    const onViewReceipts = vi.fn()
    load({ transactions: [tx(1, 'needs_receipt', 80), tx(2, 'checked', 349, { available_on: '2026-12-19T12:00:00Z' })], coming_cents: 429, needs_receipt_cents: 80 }, { onViewReceipts })
    fireEvent.click(await screen.findByRole('button', { name: /eggs 1, Up to \$0.80, Coming/ }))
    let dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('Next step')).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Add receipt' }))
    expect(onViewReceipts).toHaveBeenCalled()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))

    fireEvent.click(screen.getByRole('button', { name: /eggs 2, \$3.49, Coming/ }))
    dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('No action needed.')).toBeInTheDocument()
    expect(within(dialog).getByText(/It moves to your balance on/)).toBeInTheDocument()
  })

  it('promises no monthly schedule and no share of brand revenue', async () => {
    load({ transactions: [tx(1, 'paid', 50)], paid_cents: 50 })
    await screen.findByText('Available balance')
    expect(screen.queryByText(/Paid monthly/)).not.toBeInTheDocument()
    expect(screen.queryByText(/30%/)).not.toBeInTheDocument()
  })

  it('shows the balance and "Cash out opens soon" while cash out is closed', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400, venmo_username: 'alexm', cashout_enabled: false })
    expect(await screen.findByText('$4.00', { selector: '[data-total]' })).toBeInTheDocument()
    expect(screen.getByText('Cash out opens soon.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Send \$4.00|Cash out/ })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /eggs 1/ }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('It is in your balance. Cash out opens soon.')).toBeInTheDocument()
    expect(within(dialog).queryByRole('button', { name: /Send|Cash out/ })).not.toBeInTheDocument()
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('"Change" saves a new username without cashing out, even while cash out is closed', async () => {
    load({ transactions: [tx(1, 'available', 400)], available_cents: 400, venmo_username: 'alexm', cashout_enabled: false })
    fireEvent.click(await screen.findByRole('button', { name: 'Change Venmo username' }))
    const dialog = screen.getByRole('dialog', { name: 'Where should we send it?' })
    expect(within(dialog).getByLabelText('Your Venmo username')).toHaveValue('alexm')
    fireEvent.change(within(dialog).getByLabelText('Your Venmo username'), { target: { value: 'alex-new' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(fetchAction).toHaveBeenCalledWith('/api/earnings/venmo', expect.objectContaining({ method: 'PUT', body: JSON.stringify({ venmo_username: 'alex-new' }) })))
    expect(vi.mocked(fetchAction).mock.calls.some(c => c[0] === '/api/earnings/cashout')).toBe(false)
  })

  it('a rebate whose receipt is in asks for nothing more', async () => {
    load({ transactions: [tx(1, 'checking', 200)], coming_cents: 200 })
    expect(await screen.findByText('Receipt in · Penny is checking it')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add receipt' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /eggs 1, \$2.00, Coming/ }))
    expect(within(screen.getByRole('dialog')).getByText('No action needed.')).toBeInTheDocument()
  })

  it('a rebate waiting on the brand promises no date', async () => {
    load({ transactions: [tx(1, 'waiting_funding', 300)], coming_cents: 300 })
    expect(await screen.findByText('Checked · Waiting on the brand')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /eggs 1, \$3.00, Coming/ }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/waiting on the brand's payment, so there is no date yet/)).toBeInTheDocument()
    expect(within(dialog).getByText('No action needed.')).toBeInTheDocument()
  })

  it('offers a retry when the balance cannot load', async () => {
    vi.mocked(fetchAPI).mockResolvedValue(null as never)
    render(<EarningsScreen onBack={vi.fn()} />)
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeInTheDocument()
  })
})
