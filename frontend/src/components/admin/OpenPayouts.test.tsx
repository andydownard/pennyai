import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { OpenPayouts, type OpenPayout } from './OpenPayouts'

const open = (over: Partial<OpenPayout> = {}): OpenPayout => ({
  id: 5, user_id: 'u1', name: 'Pat', email: 'pat@example.com', amount_cents: 400,
  venmo_username: 'alexm', created_at: '2026-12-12T00:00:00Z', rebate_count: 2,
  claim: '', ...over,
})

function stub(routes: Record<string, () => Partial<Response>>) {
  const f = vi.fn((url: string) => Promise.resolve({ json: () => Promise.resolve([]), ...(routes[url] || (() => ({ ok: true })))() } as Response))
  vi.stubGlobal('fetch', f)
  return f
}

const openList = (p: OpenPayout) => ({ '/api/admin/payouts/open': () => ({ ok: true, json: () => Promise.resolve([p]) }) })

describe('OpenPayouts', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('lists sending payouts with the Venmo username to pay', async () => {
    stub(openList(open()))
    render(<OpenPayouts refreshKey={0} showToast={vi.fn()} />)
    expect(await screen.findByText('Pat · $4.00 to @alexm')).toBeInTheDocument()
    expect(screen.getByText(/Payout #5 · 2 rebates/)).toBeInTheDocument()
  })

  it('renders nothing when no payout is open', async () => {
    const f = stub({ '/api/admin/payouts/open': () => ({ ok: true, json: () => Promise.resolve([]) }) })
    const { container } = render(<OpenPayouts refreshKey={0} showToast={vi.fn()} />)
    await waitFor(() => expect(f).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('asks the admin to claim a payout before anything is sent, then shows the server recipient', async () => {
    const f = stub({
      ...openList(open()),
      '/api/admin/payouts/5/claim': () => ({ ok: true, json: () => Promise.resolve({ claim: 'mine', venmo_username: 'alex-new', amount_cents: 400 }) }),
    })
    const toast = vi.fn()
    render(<OpenPayouts refreshKey={0} showToast={toast} />)
    expect(await screen.findByText('Claim it before you send anything in Venmo.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Mark sent' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: "I'm sending this" }))
    expect(await screen.findByRole('button', { name: 'Mark sent' })).toBeInTheDocument()
    expect(f).toHaveBeenCalledWith('/api/admin/payouts/5/claim', expect.objectContaining({ method: 'POST' }))
    expect(screen.getByText('Pat · $4.00 to @alex-new')).toBeInTheDocument()
    expect(toast).toHaveBeenCalledWith('Send $4.00 to @alex-new in Venmo now, then record the transaction id.')
  })

  it('takes over an expired claim only after confirming it was not sent', async () => {
    const f = stub({
      ...openList(open({ claim: 'other_expired' })),
      '/api/admin/payouts/5/claim': () => ({ ok: true, json: () => Promise.resolve({ claim: 'mine', venmo_username: 'alexm', amount_cents: 400 }) }),
    })
    const toast = vi.fn()
    render(<OpenPayouts refreshKey={0} showToast={toast} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Take over' }))
    expect(toast).toHaveBeenCalledWith('Confirm it was not sent first', 'error')
    expect(f).toHaveBeenCalledTimes(1)
    fireEvent.change(screen.getByLabelText('Confirm payout 5 was not sent'), { target: { value: 'venmo_checked_not_sent' } })
    fireEvent.click(screen.getByRole('button', { name: 'Take over' }))
    expect(await screen.findByRole('button', { name: 'Mark sent' })).toBeInTheDocument()
    expect(f).toHaveBeenCalledWith('/api/admin/payouts/5/claim', expect.objectContaining({ body: JSON.stringify({ takeover_reason: 'venmo_checked_not_sent' }) }))
  })

  it('an expired claim of my own must be claimed again before recording', async () => {
    stub(openList(open({ claim: 'mine_expired' })))
    render(<OpenPayouts refreshKey={0} showToast={vi.fn()} />)
    expect(await screen.findByText('Your claim expired. Claim it again before you record anything.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Mark sent' })).not.toBeInTheDocument()
  })

  it('shows no controls while another admin is sending it', async () => {
    stub(openList(open({ claim: 'other' })))
    render(<OpenPayouts refreshKey={0} showToast={vi.fn()} />)
    expect(await screen.findByText('Another admin is sending this payout.')).toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it('Mark sent needs the transaction id and posts it', async () => {
    const f = stub(openList(open({ claim: 'mine' })))
    const toast = vi.fn()
    render(<OpenPayouts refreshKey={0} showToast={toast} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Mark sent' }))
    expect(toast).toHaveBeenCalledWith('Enter the Venmo transaction id first', 'error')
    expect(f).toHaveBeenCalledTimes(1)

    fireEvent.change(screen.getByLabelText('Venmo transaction id for payout 5'), { target: { value: ' 3141592653589793238 ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Mark sent' }))
    await waitFor(() => expect(toast).toHaveBeenCalledWith('Marked $4.00 paid for Pat'))
    expect(f).toHaveBeenCalledWith('/api/admin/payouts/5/sent', expect.objectContaining({ method: 'POST', body: JSON.stringify({ transfer_ref: '3141592653589793238' }) }))
    expect(screen.queryByText('Pat · $4.00 to @alexm')).not.toBeInTheDocument()
  })

  it('Mark failed needs a listed reason and shows the server refusal on error', async () => {
    const f = stub({
      ...openList(open({ claim: 'mine' })),
      '/api/admin/payouts/5/failed': () => ({ ok: false, json: () => Promise.resolve({ error: 'This payout is already paid.' }) }),
    })
    const toast = vi.fn()
    render(<OpenPayouts refreshKey={0} showToast={toast} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Mark failed' }))
    expect(toast).toHaveBeenCalledWith('Pick why it failed first', 'error')
    fireEvent.change(screen.getByLabelText('Why payout 5 failed'), { target: { value: 'username_not_found' } })
    fireEvent.click(screen.getByRole('button', { name: 'Mark failed' }))
    await waitFor(() => expect(toast).toHaveBeenCalledWith('This payout is already paid.', 'error'))
    expect(f).toHaveBeenCalledWith('/api/admin/payouts/5/failed', expect.objectContaining({ body: JSON.stringify({ reason: 'username_not_found' }) }))
  })
})
