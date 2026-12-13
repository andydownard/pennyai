import { useEffect, useRef } from 'react'

// EventSource.readyState once the browser has given up on the connection for good.
const READY_STATE_CLOSED = 2
// Pause before a new stream is opened: 1 s, then 2 s, 4 s ... never more than 30 s.
const RECONNECT_FIRST_MS = 1000
const RECONNECT_MAX_MS = 30_000
// Rapid mutations should cost one reload, not one each.
const LIST_UPDATE_DEBOUNCE_MS = 500

interface UseListStreamOptions {
  /** Hold a stream open only while true (the home screen). */
  enabled: boolean
  /** Close the stream and open a fresh one when this changes (the household did). */
  epoch: number
  /** The list changed somewhere else, or may have while the stream was down: reload it. */
  onListUpdate: () => void
  /** The server finished a slow command and pushed its result. */
  onCommandResult: (data: unknown) => void
}

/**
 * Real-time list sync over Server-Sent Events.
 *
 * An error does not end the stream. While the browser is retrying by itself we leave it
 * alone. When the browser gives up (a 502 during a deploy, a 401, a long outage) we open a
 * new stream after a pause that doubles up to 30 s, one attempt at a time. When a stream
 * comes back after an error, the list is reloaded once: events sent while it was down are
 * not replayed. A 401 is still handled by the next ordinary request.
 */
export function useListStream({ enabled, epoch, onListUpdate, onCommandResult }: UseListStreamOptions) {
  // Callbacks are read through refs, so a new one never reopens the stream.
  const onListUpdateRef = useRef(onListUpdate)
  onListUpdateRef.current = onListUpdate
  const onCommandResultRef = useRef(onCommandResult)
  onCommandResultRef.current = onCommandResult

  useEffect(() => {
    if (!enabled) return

    let es: EventSource | null = null
    let reconnectTimer: ReturnType<typeof setTimeout> | null = null
    let debounceTimer: ReturnType<typeof setTimeout> | null = null
    let failures = 0 // in a row; sets the next pause
    let missedEvents = false // an error since the last open, so events may have been lost

    const connect = () => {
      let stream: EventSource
      try {
        stream = new EventSource('/api/list/stream')
      } catch {
        return // SSE not supported here; the list still reloads when the user returns to it
      }
      es = stream

      stream.addEventListener('list-update', () => {
        if (debounceTimer) clearTimeout(debounceTimer)
        debounceTimer = setTimeout(() => {
          debounceTimer = null
          onListUpdateRef.current()
        }, LIST_UPDATE_DEBOUNCE_MS)
      })

      // Async command results — pushed by the server after slow-path parsing completes
      stream.addEventListener('command-result', (event: MessageEvent) => {
        try {
          onCommandResultRef.current(JSON.parse(event.data))
        } catch (err) {
          console.error('[sse] failed to parse command-result:', err)
        }
      })

      stream.onopen = () => {
        if (stream !== es) return
        failures = 0
        if (missedEvents) {
          missedEvents = false
          onListUpdateRef.current()
        }
      }

      stream.onerror = () => {
        if (stream !== es) return // a stream we have already replaced or closed
        missedEvents = true
        // Still CONNECTING: the browser is retrying this stream by itself. Leave it.
        if (stream.readyState !== READY_STATE_CLOSED) return
        stream.close()
        if (reconnectTimer) return // an attempt is already waiting
        const pause = Math.min(RECONNECT_FIRST_MS * 2 ** failures, RECONNECT_MAX_MS)
        failures += 1
        reconnectTimer = setTimeout(() => {
          reconnectTimer = null
          connect()
        }, pause)
      }
    }

    connect()

    return () => {
      const open = es
      es = null
      if (reconnectTimer) clearTimeout(reconnectTimer)
      if (debounceTimer) clearTimeout(debounceTimer)
      open?.close()
    }
  }, [enabled, epoch])
}
