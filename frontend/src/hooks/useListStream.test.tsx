import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useListStream } from './useListStream'

// jsdom has no EventSource. This stand-in records every stream the hook opens and
// lets a test play the browser's part: open, fail, deliver an event.
class FakeEventSource {
  static instances: FakeEventSource[] = []
  static CONNECTING = 0
  static OPEN = 1
  static CLOSED = 2
  readyState = 0
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  close = vi.fn(() => { this.readyState = FakeEventSource.CLOSED })
  private listeners: Record<string, Array<(e: MessageEvent) => void>> = {}
  constructor(public url: string) { FakeEventSource.instances.push(this) }
  addEventListener(type: string, fn: (e: MessageEvent) => void) {
    (this.listeners[type] ||= []).push(fn)
  }
  /** The connection came up. */
  open() { this.readyState = FakeEventSource.OPEN; this.onopen?.() }
  /** The connection failed. 0 = the browser is retrying by itself, 2 = it gave up. */
  fail(readyState: number) { this.readyState = readyState; this.onerror?.() }
  /** The server sent an event. */
  emit(type: string, data = '{}') {
    for (const fn of this.listeners[type] || []) fn({ data } as MessageEvent)
  }
}

const streams = () => FakeEventSource.instances
const latest = () => FakeEventSource.instances[FakeEventSource.instances.length - 1]
const advance = (ms: number) => act(() => { vi.advanceTimersByTime(ms) })

function makeProps(over: Partial<Parameters<typeof useListStream>[0]> = {}) {
  return {
    enabled: true,
    epoch: 0,
    onListUpdate: vi.fn(),
    onCommandResult: vi.fn(),
    ...over,
  }
}

beforeEach(() => {
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  vi.useFakeTimers()
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('useListStream: opening and closing', () => {
  it('opens one stream on /api/list/stream while enabled', () => {
    renderHook(() => useListStream(makeProps()))
    expect(streams()).toHaveLength(1)
    expect(streams()[0].url).toBe('/api/list/stream')
  })

  it('opens nothing while disabled, and one stream once enabled', () => {
    const props = makeProps({ enabled: false })
    const { rerender } = renderHook((p) => useListStream(p), { initialProps: props })
    expect(streams()).toHaveLength(0)
    rerender({ ...props, enabled: true })
    expect(streams()).toHaveLength(1)
  })

  it('closes the stream when disabled', () => {
    const props = makeProps()
    const { rerender } = renderHook((p) => useListStream(p), { initialProps: props })
    const only = latest()
    act(() => only.open())
    rerender({ ...props, enabled: false })
    expect(only.close).toHaveBeenCalledTimes(1)
    advance(120_000)
    expect(streams()).toHaveLength(1)
  })

  it('closes the stream on unmount', () => {
    const { unmount } = renderHook(() => useListStream(makeProps()))
    const only = latest()
    unmount()
    expect(only.close).toHaveBeenCalledTimes(1)
  })

  it('cancels a waiting reconnect and a waiting reload when disabled', () => {
    const props = makeProps()
    const { rerender } = renderHook((p) => useListStream(p), { initialProps: props })
    const first = latest()
    first.emit('list-update') // a reload is waiting on the debounce
    act(() => first.fail(FakeEventSource.CLOSED)) // and a reconnect on the backoff
    rerender({ ...props, enabled: false })
    advance(120_000)
    expect(streams()).toHaveLength(1)
    expect(props.onListUpdate).not.toHaveBeenCalled()
  })

  it('cancels a waiting reconnect and a waiting reload on unmount', () => {
    const props = makeProps()
    const { unmount } = renderHook(() => useListStream(props))
    const first = latest()
    first.emit('list-update')
    act(() => first.fail(FakeEventSource.CLOSED))
    unmount()
    advance(120_000)
    expect(streams()).toHaveLength(1)
    expect(props.onListUpdate).not.toHaveBeenCalled()
  })

  it('closes the old stream and opens a fresh one when the epoch changes', () => {
    const props = makeProps()
    const { rerender } = renderHook((p) => useListStream(p), { initialProps: props })
    const first = latest()
    act(() => first.open())
    rerender({ ...props, epoch: 1 })
    expect(first.close).toHaveBeenCalled()
    expect(streams()).toHaveLength(2)
    // The caller reloads the list itself when it bumps the epoch, so the fresh
    // stream's first open is not a catch-up.
    act(() => latest().open())
    expect(props.onListUpdate).not.toHaveBeenCalled()
  })

  it('does not reopen the stream when only the callbacks change', () => {
    const props = makeProps()
    const { rerender } = renderHook((p) => useListStream(p), { initialProps: props })
    const newer = vi.fn()
    rerender({ ...props, onListUpdate: newer })
    expect(streams()).toHaveLength(1)
    expect(streams()[0].close).not.toHaveBeenCalled()
    // ...and the newest callback is the one that runs.
    streams()[0].emit('list-update')
    advance(500)
    expect(newer).toHaveBeenCalledTimes(1)
    expect(props.onListUpdate).not.toHaveBeenCalled()
  })

  it('does nothing, and does not retry, where EventSource is unavailable', () => {
    vi.stubGlobal('EventSource', function Unsupported() { throw new Error('unsupported') })
    expect(() => renderHook(() => useListStream(makeProps()))).not.toThrow()
    advance(120_000)
    expect(streams()).toHaveLength(0)
  })
})

describe('useListStream: errors and reconnects', () => {
  it('reconnects after the stream closes for good', () => {
    renderHook(() => useListStream(makeProps()))
    act(() => latest().fail(FakeEventSource.CLOSED))
    expect(streams()).toHaveLength(1) // not before the backoff
    advance(1000)
    expect(streams()).toHaveLength(2)
    expect(latest().url).toBe('/api/list/stream')
  })

  it('leaves a stream the browser is retrying by itself alone', () => {
    renderHook(() => useListStream(makeProps()))
    const first = latest()
    act(() => first.fail(FakeEventSource.CONNECTING))
    advance(120_000)
    expect(first.close).not.toHaveBeenCalled()
    expect(streams()).toHaveLength(1)
  })

  it('opens exactly one new stream however many errors a closed stream reports', () => {
    renderHook(() => useListStream(makeProps()))
    const first = latest()
    act(() => { first.fail(FakeEventSource.CLOSED); first.fail(FakeEventSource.CLOSED); first.fail(FakeEventSource.CLOSED) })
    advance(120_000)
    expect(streams()).toHaveLength(2)
  })

  it('ignores a late error from a stream it already replaced', () => {
    renderHook(() => useListStream(makeProps()))
    const first = latest()
    act(() => first.fail(FakeEventSource.CLOSED))
    advance(1000)
    expect(streams()).toHaveLength(2)
    act(() => first.fail(FakeEventSource.CLOSED))
    advance(120_000)
    expect(streams()).toHaveLength(2)
  })

  it('waits 1s, 2s, 4s ... and never more than 30s between attempts', () => {
    renderHook(() => useListStream(makeProps()))
    const delays = [1000, 2000, 4000, 8000, 16000, 30000, 30000, 30000, 30000, 30000]
    for (const delay of delays) {
      const before = streams().length
      act(() => latest().fail(FakeEventSource.CLOSED))
      advance(delay - 1)
      expect(streams()).toHaveLength(before) // not a moment early
      advance(1)
      expect(streams()).toHaveLength(before + 1) // and on time
    }
  })

  it('a successful open starts the backoff over', () => {
    renderHook(() => useListStream(makeProps()))
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(1000)
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(2000)
    expect(streams()).toHaveLength(3)
    act(() => latest().open())
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(999)
    expect(streams()).toHaveLength(3)
    advance(1)
    expect(streams()).toHaveLength(4)
  })
})

describe('useListStream: catching up', () => {
  it('does not reload on the first open', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    act(() => latest().open())
    expect(props.onListUpdate).not.toHaveBeenCalled()
  })

  it('reloads once when a replacement stream opens after an error', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    act(() => latest().open())
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(1000)
    expect(props.onListUpdate).not.toHaveBeenCalled() // not until it is back up
    act(() => latest().open())
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
  })

  it('reloads once when the browser retried the same stream and it came back', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    const only = latest()
    act(() => only.open())
    act(() => only.fail(FakeEventSource.CONNECTING))
    act(() => only.open())
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
    expect(streams()).toHaveLength(1)
  })

  it('reloads once when the first stream failed before it ever opened and a later one did', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(1000)
    act(() => latest().open())
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
  })

  it('reloads once however many errors came before the stream opened again', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    act(() => latest().open())
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(1000)
    act(() => latest().fail(FakeEventSource.CLOSED))
    advance(2000)
    act(() => latest().open())
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
    // Opening again with no error in between is not a catch-up.
    act(() => latest().open())
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
  })
})

describe('useListStream: events', () => {
  it('turns a burst of list-update events into one reload 500 ms after the last', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    latest().emit('list-update')
    advance(300)
    latest().emit('list-update')
    advance(499)
    expect(props.onListUpdate).not.toHaveBeenCalled()
    advance(1)
    expect(props.onListUpdate).toHaveBeenCalledTimes(1)
  })

  it('delivers command-result with the parsed data', () => {
    const props = makeProps()
    renderHook(() => useListStream(props))
    latest().emit('command-result', JSON.stringify({ action: 'add', items: [{ id: 7 }] }))
    expect(props.onCommandResult).toHaveBeenCalledWith({ action: 'add', items: [{ id: 7 }] })
  })

  it('survives a command-result that is not JSON', () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const props = makeProps()
    renderHook(() => useListStream(props))
    expect(() => latest().emit('command-result', '{not json')).not.toThrow()
    expect(props.onCommandResult).not.toHaveBeenCalled()
    expect(consoleError).toHaveBeenCalled()
  })
})
