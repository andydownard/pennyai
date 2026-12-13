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
  it('asks first with the money notice from the server; Cancel deletes nothing', async () => {
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 409, error: NOTICE })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    const alert = await screen.findByRole('alertdialog', { name: 'Delete your account?' })
    expect(alert).toHaveTextContent(NOTICE)
    expect(fetchAction).toHaveBeenCalledWith('/api/account/delete', expect.objectContaining({ method: 'POST', body: '{}' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(fetchAction).toHaveBeenCalledTimes(1)
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })

  it('Delete confirms on the server, then signs out', async () => {
    vi.mocked(fetchAction)
      .mockResolvedValueOnce({ ok: false, status: 409, error: NOTICE })
      .mockResolvedValueOnce({ ok: true, status: 200 })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(props.onAccountDeleted).toHaveBeenCalledTimes(1))
    expect(fetchAction).toHaveBeenLastCalledWith('/api/account/delete', expect.objectContaining({ body: JSON.stringify({ confirm: true }) }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
  })

  it('a failed delete shows the error toast and stays signed in', async () => {
    vi.mocked(fetchAction)
      .mockResolvedValueOnce({ ok: false, status: 409, error: NOTICE })
      .mockResolvedValueOnce({ ok: false, status: 500, error: 'Failed to delete your account' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(props.onAccountDeleted).not.toHaveBeenCalled()
  })

  it('an unanswered ask opens no alert and shows the error toast', async () => {
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 0, error: 'Network error' })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(screen.queryByRole('alertdialog')).toBeNull()
  })

  it('leaves a 401 to the session-expired handler', async () => {
    vi.mocked(fetchAction).mockResolvedValueOnce({ ok: false, status: 401 })
    const props = renderSection()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete my account' }))
    await waitFor(() => expect(fetchAction).toHaveBeenCalledTimes(1))
    expect(props.showToast).not.toHaveBeenCalled()
    expect(screen.queryByRole('alertdialog')).toBeNull()
  })
})
