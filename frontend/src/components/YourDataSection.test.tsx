import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, act } from '@testing-library/react'
import { YourDataSection, EXPORT_POLL_MS, EXPORT_MAX_POLLS } from './YourDataSection'

vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
import { fetchAction, fetchAPI } from '../api'

// Build requirement 6: Download my data and Delete my account in Penny
// settings. The server owns every rule; the section shows what it says.

const NOTICE = "You have $4.00 to cash out. Do that first. Money still coming can't be paid after you delete. Your list and history are deleted within 30 days."

function renderSection() {
  const props = { showToast: vi.fn(), onAccountDeleted: vi.fn() }
  render(<YourDataSection {...props} />)
  return props
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchAPI).mockResolvedValue({ status: 'none' })
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
})

afterEach(() => {
  vi.useRealTimers()
})

describe('YourDataSection: Download my data', () => {
  it('offers Download my data when there is no file', async () => {
    renderSection()
    expect(await screen.findByRole('button', { name: 'Download my data' })).toBeInTheDocument()
    expect(screen.getByText('Your data')).toBeInTheDocument()
    expect(fetchAPI).toHaveBeenCalledWith('/api/account/export')
  })

  it('asks the server for the file, then shows Preparing your file', async () => {
    renderSection()
    const button = await screen.findByRole('button', { name: 'Download my data' })
    vi.mocked(fetchAPI).mockResolvedValue({ status: 'preparing' })
    fireEvent.click(button)
    expect(await screen.findByRole('status')).toHaveTextContent(/^Preparing your file\.$/)
    expect(fetchAction).toHaveBeenCalledWith('/api/account/export', expect.objectContaining({ method: 'POST' }))
    expect(screen.queryByRole('button', { name: 'Download my data' })).toBeNull()
  })

  it('says the file is emailed only when the server says it will be', async () => {
    vi.mocked(fetchAPI).mockResolvedValue({ status: 'preparing', will_email: true })
    renderSection()
    expect(await screen.findByRole('status')).toHaveTextContent("Preparing your file. We'll email it to you.")
  })

  it('shows Download ready as a link to the file', async () => {
    vi.mocked(fetchAPI).mockResolvedValue({ status: 'ready', download_url: '/api/account/export/download?token=abc' })
    renderSection()
    const link = await screen.findByRole('link', { name: 'Download ready' })
    expect(link).toHaveAttribute('href', '/api/account/export/download?token=abc')
    expect(link).toHaveAttribute('download')
    expect(screen.queryByRole('button', { name: 'Download my data' })).toBeNull()
  })

  it('checks again while the file is made, and stops once it is ready', async () => {
    vi.useFakeTimers()
    vi.mocked(fetchAPI)
      .mockResolvedValueOnce({ status: 'preparing' })
      .mockResolvedValue({ status: 'ready', download_url: '/api/account/export/download?token=abc' })
    renderSection()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByRole('status')).toHaveTextContent('Preparing your file.')
    await act(async () => { await vi.advanceTimersByTimeAsync(EXPORT_POLL_MS) })
    expect(screen.getByRole('link', { name: 'Download ready' })).toBeInTheDocument()
    await act(async () => { await vi.advanceTimersByTimeAsync(EXPORT_POLL_MS * 5) })
    expect(fetchAPI).toHaveBeenCalledTimes(2)
  })

  it('stops checking after a while if the file is still being made', async () => {
    vi.useFakeTimers()
    vi.mocked(fetchAPI).mockResolvedValue({ status: 'preparing' })
    renderSection()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    await act(async () => { await vi.advanceTimersByTimeAsync(EXPORT_POLL_MS * (EXPORT_MAX_POLLS + 10)) })
    expect(fetchAPI).toHaveBeenCalledTimes(1 + EXPORT_MAX_POLLS)
    expect(screen.getByRole('status')).toHaveTextContent('Preparing your file.')
  })

  it('a failed request shows the error toast and keeps the button', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500, error: 'Error 500' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Download my data' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(screen.getByRole('button', { name: 'Download my data' })).toBeInTheDocument()
  })

  it('sends one request per tap', async () => {
    let finish: (v: { ok: boolean; status: number }) => void = () => {}
    vi.mocked(fetchAction).mockReturnValue(new Promise(r => { finish = r }))
    renderSection()
    const button = await screen.findByRole('button', { name: 'Download my data' })
    fireEvent.click(button)
    fireEvent.click(button)
    expect(fetchAction).toHaveBeenCalledTimes(1)
    await act(async () => { finish({ ok: true, status: 200 }) })
  })
})

describe('YourDataSection: Delete my account', () => {
  // GET /api/account/export answers the file; GET /api/account/delete the
  // alert's copy and its confirm token (or null when unanswered).
  const terms = (deleteTerms: unknown) =>
    vi.mocked(fetchAPI).mockImplementation(async (url: string) =>
      url === '/api/account/delete' ? deleteTerms : { status: 'none' })

  it('asks first with the money notice from the server; Cancel deletes nothing', async () => {
    terms({ notice: NOTICE, confirm: 'tok' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    const alert = await screen.findByRole('alertdialog', { name: 'Delete your account?' })
    expect(alert).toHaveTextContent(NOTICE)
    expect(fetchAPI).toHaveBeenCalledWith('/api/account/delete')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(fetchAction).not.toHaveBeenCalled()
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })

  it('Delete confirms that alert on the server, then signs out', async () => {
    terms({ notice: NOTICE, confirm: 'tok' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(props.onAccountDeleted).toHaveBeenCalledTimes(1))
    expect(fetchAction).toHaveBeenCalledTimes(1)
    expect(fetchAction).toHaveBeenCalledWith('/api/account/delete', expect.objectContaining({ method: 'POST', body: JSON.stringify({ confirm: 'tok' }) }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
  })

  it('an alert that no longer holds shows what the server says and deletes nothing', async () => {
    terms({ notice: NOTICE, confirm: 'tok' })
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 409, error: 'Something changed. Open Delete my account again.' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something changed. Open Delete my account again.', 'error'))
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })

  it('a failed delete shows the error toast and stays signed in', async () => {
    terms({ notice: NOTICE, confirm: 'tok' })
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500, error: 'Failed to delete your account' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })

  it('an unanswered ask opens no alert and shows the error toast', async () => {
    terms(null)
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('leaves a 401 on Delete to the session-expired handler', async () => {
    terms({ notice: NOTICE, confirm: 'tok' })
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 401 })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(fetchAction).toHaveBeenCalledTimes(1))
    expect(props.showToast).not.toHaveBeenCalled()
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })
})
