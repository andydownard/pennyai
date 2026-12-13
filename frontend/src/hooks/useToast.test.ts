import { describe, it, expect, vi, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useToast } from './useToast'

afterEach(() => { vi.useRealTimers() })

describe('useToast clearToastIf (G28 undo)', () => {
  it('clears the toast only when it still shows that message', () => {
    vi.useFakeTimers()
    const r = renderHook(() => useToast())
    act(() => { r.result.current.showToast('Removed Milk.', 'success', { label: 'Undo', onClick: () => {} }) })
    act(() => { r.result.current.clearToastIf('Removed Eggs.') })
    expect(r.result.current.toast?.message).toBe('Removed Milk.')
    act(() => { r.result.current.clearToastIf('Removed Milk.') })
    expect(r.result.current.toast).toBeNull()
  })

  it('a newer toast is not cleared by an older message, and keeps its own timer', () => {
    vi.useFakeTimers()
    const r = renderHook(() => useToast())
    act(() => { r.result.current.showToast('Removed Milk.', 'success', { label: 'Undo', onClick: () => {} }) })
    act(() => { r.result.current.showToast('Added eggs') })
    act(() => { r.result.current.clearToastIf('Removed Milk.') })
    expect(r.result.current.toast?.message).toBe('Added eggs')
    act(() => { vi.advanceTimersByTime(6250) })
    expect(r.result.current.toast).toBeNull()
  })
})
