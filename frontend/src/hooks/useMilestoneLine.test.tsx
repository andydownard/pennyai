// Milestones stay, but speak through Penny's line (no modal), once.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { useMilestoneLine } from './useMilestoneLine'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))
import { fetchAPI } from '../api'
const api = vi.mocked(fetchAPI)

beforeEach(() => api.mockReset())

describe('useMilestoneLine', () => {
  it('does nothing until Home is active', () => {
    renderHook(() => useMilestoneLine(false, vi.fn()))
    expect(api).not.toHaveBeenCalled()
  })

  it('says a reached milestone in Penny\'s line and acknowledges it once', async () => {
    api.mockImplementation(((url: string) => Promise.resolve(url === '/api/milestones/check'
      ? { milestone: { cents: 1000, dollars: '$10' } } : { success: true })) as never)
    const say = vi.fn()
    const { rerender } = renderHook(({ a }) => useMilestoneLine(a, say), { initialProps: { a: true } })
    await waitFor(() => expect(say).toHaveBeenCalledWith("You've passed $10 in rebates with Groflo. Nice work."))
    await waitFor(() => expect(api).toHaveBeenCalledWith('/api/milestones/ack', expect.objectContaining({ method: 'POST', body: JSON.stringify({ cents: 1000 }) })))
    rerender({ a: false }); rerender({ a: true })
    expect(api.mock.calls.filter(c => c[0] === '/api/milestones/check')).toHaveLength(1)
    expect(say).toHaveBeenCalledTimes(1)
  })

  it('says nothing without a milestone', async () => {
    api.mockResolvedValue({ milestone: null })
    const say = vi.fn()
    renderHook(() => useMilestoneLine(true, say))
    await waitFor(() => expect(api).toHaveBeenCalledTimes(1))
    expect(say).not.toHaveBeenCalled()
  })
})
