// NPS is asked once, right after a receipt has been read, never on app open.
// The server throttle (NPS_INTERVAL_DAYS, /api/nps/check) and the persisted
// dismissal both hold.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useNpsPrompt } from './useNpsPrompt'

vi.mock('../api', () => ({ fetchAPI: vi.fn(), fetchAction: vi.fn() }))
import { fetchAPI, fetchAction } from '../api'

const api = vi.mocked(fetchAPI)
const action = vi.mocked(fetchAction)

function setup() {
  const showToast = vi.fn()
  const hook = renderHook(() => useNpsPrompt(showToast))
  return { showToast, ...hook }
}

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
})

describe('useNpsPrompt', () => {
  it('does not ask or check on mount (never on app open)', () => {
    const { result } = setup()
    expect(result.current.showNPS).toBe(false)
    expect(api).not.toHaveBeenCalled()
  })

  it('asks after a receipt when the server says it is time', async () => {
    api.mockResolvedValue({ show_nps: true })
    const { result } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    expect(api).toHaveBeenCalledWith('/api/nps/check')
    expect(result.current.showNPS).toBe(true)
  })

  it('stays quiet when the server throttle says no', async () => {
    api.mockResolvedValue({ show_nps: false })
    const { result } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    expect(result.current.showNPS).toBe(false)
  })

  it('asks at most once per session', async () => {
    api.mockResolvedValue({ show_nps: true })
    const { result } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    act(() => result.current.closeNPS())
    await act(async () => { await result.current.askAfterReceipt() })
    expect(api.mock.calls.filter(c => c[0] === '/api/nps/check')).toHaveLength(1)
    expect(result.current.showNPS).toBe(false)
  })

  it('respects a recent persisted dismissal without asking the server', async () => {
    localStorage.setItem('nps_dismissed_at', String(Date.now() - 86400000))
    const { result } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    expect(api).not.toHaveBeenCalled()
    expect(result.current.showNPS).toBe(false)
  })

  it('closing persists the dismissal and tells the server', async () => {
    api.mockResolvedValue({ show_nps: true })
    const { result } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    act(() => result.current.closeNPS())
    expect(result.current.showNPS).toBe(false)
    expect(localStorage.getItem('nps_dismissed_at')).toBeTruthy()
    expect(api).toHaveBeenCalledWith('/api/nps/dismiss', { method: 'POST' })
  })

  it('submitting saves the score once and closes', async () => {
    api.mockResolvedValue({ show_nps: true })
    action.mockResolvedValue({ ok: true, status: 200 })
    const { result, showToast } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    await act(async () => { await result.current.submitNPS(9, 'nice') })
    expect(action).toHaveBeenCalledTimes(1)
    expect(JSON.parse(action.mock.calls[0][1]!.body as string)).toEqual({ score: 9, comment: 'nice' })
    expect(result.current.showNPS).toBe(false)
    expect(showToast).toHaveBeenCalledWith('Thanks for your feedback!')
  })

  it('a failed submit keeps the question open', async () => {
    api.mockResolvedValue({ show_nps: true })
    action.mockResolvedValue({ ok: false, status: 500 })
    const { result, showToast } = setup()
    await act(async () => { await result.current.askAfterReceipt() })
    await act(async () => { await result.current.submitNPS(3, '') })
    expect(result.current.showNPS).toBe(true)
    expect(showToast).toHaveBeenCalledWith("Couldn't save your answer. Try again.", 'error')
  })
})
