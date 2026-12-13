import { useEffect, useRef, useState } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { FONT, FONT_BASE, FONT_SM, text, buttons } from '../styles'
import { track } from '../analytics'
import { forgetJoinCode, stashJoinCode, type PromptSource } from '../auth/pendingLinks'

// How long the person waits for the server before the join is treated as not
// having gone through. The server joins in one step and answers a repeat with
// "You're already in this household.", so trying again is always safe.
const JOIN_TIMEOUT_MS = 15_000

const RETRY_MESSAGE = 'Could not join right now. Try again.'
const LEAVE_LINE = "You'll leave your current household. Your own items come with you."

interface JoinPromptProps {
  name: string
  code: string
  /**
   * Whether joining would take the person out of a household they share with
   * someone. undefined until that is known: the join button waits for it, so
   * nobody can tap through before the warning has had its chance to appear.
   */
  inHousehold?: boolean
  /** Where the invite came from. Measurement only. */
  source?: PromptSource
  onJoined: (message: string) => void
  onError: (message: string) => void
  onClose: () => void
}

interface JoinReply {
  penny_message?: unknown
  message?: unknown
  warning?: unknown
  error?: unknown
  needs_confirm?: unknown
}

const asText = (value: unknown): string => (typeof value === 'string' ? value : '')

async function postJoin(body: Record<string, unknown>): Promise<{ ok: boolean; status: number; data: JoinReply | null }> {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), JOIN_TIMEOUT_MS)
  try {
    const res = await fetch('/api/join', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal: controller.signal,
    })
    const data: JoinReply | null = await res.json().catch(() => null)
    return { ok: res.ok, status: res.status, data }
  } finally {
    clearTimeout(timer)
  }
}

export function JoinPrompt({ name, code, inHousehold, source = 'join_link', onJoined, onError, onClose }: JoinPromptProps) {
  const [busy, setBusy] = useState(false)
  // The server asked for confirmation we did not know to ask for.
  const [needsConfirm, setNeedsConfirm] = useState(false)
  const [retryError, setRetryError] = useState('')
  // Set before any re-render, so two taps in the same moment still post once.
  const inFlight = useRef(false)
  const shown = useRef(false)

  const known = inHousehold !== undefined
  const showLeave = inHousehold === true || needsConfirm
  const joinDisabled = !known || busy

  useEffect(() => {
    if (inHousehold === undefined || shown.current) return
    shown.current = true
    track('join_prompt_shown', { source, in_household: inHousehold })
  }, [inHousehold, source])

  // The join did not go through and may yet: keep the invite and the dialog.
  const keepForRetry = (status: number, leaving: boolean) => {
    stashJoinCode(code)
    setRetryError(RETRY_MESSAGE)
    track('join_failed', { source, in_household: leaving, status })
    onError(RETRY_MESSAGE)
  }

  const join = async () => {
    if (!known || inFlight.current) return
    inFlight.current = true
    setBusy(true)
    setRetryError('')
    // Send the confirmation only if the warning was on screen when the person tapped.
    const leaving = showLeave
    try {
      let res: Awaited<ReturnType<typeof postJoin>>
      try {
        res = await postJoin(leaving ? { code, confirm_leave: true } : { code })
      } catch {
        keepForRetry(0, leaving)
        return
      }

      if (res.ok) {
        forgetJoinCode()
        track('join_confirmed', { source, in_household: leaving })
        const said = asText(res.data?.penny_message)
          || asText(res.data?.message)
          || `You joined ${name ? name + "'s" : 'the shared'} list!`
        // The server warns every joiner who had any household, a solo one included.
        // Repeat it only to someone who was told first.
        const warning = leaving ? asText(res.data?.warning) : ''
        onJoined(warning ? `${said} ${warning}` : said)
        onClose()
        return
      }

      if (res.status === 409 && res.data?.needs_confirm === true) {
        setNeedsConfirm(true)
        return
      }

      if (res.status === 429 || res.status >= 500) {
        keepForRetry(res.status, leaving)
        return
      }

      // 400, 404, 410 and the like: the invite cannot work, now or later.
      forgetJoinCode()
      track('join_failed', { source, in_household: leaving, status: res.status })
      onError(asText(res.data?.error) || 'Could not join — the invite may have expired')
      onClose()
    } finally {
      inFlight.current = false
      setBusy(false)
    }
  }

  const decline = () => {
    forgetJoinCode()
    track('join_declined', { source, in_household: showLeave })
    onClose()
  }

  return (
    <div role="presentation" style={{ position: 'fixed', inset: 0, zIndex: 9999, backgroundColor: 'rgba(0,0,0,0.5)', display: 'flex', alignItems: 'center', justifyContent: 'center', padding: '20px' }}>
      <div role="dialog" aria-modal="true" aria-label="Join shared list" style={{ backgroundColor: 'var(--surface)', borderRadius: '16px', padding: '32px 24px', boxSizing: 'border-box', maxWidth: '408px', maxHeight: '100%', overflowY: 'auto', width: '100%', textAlign: 'center' }}>
        <PennyAvatar size={64} />
        <h2 style={{ fontFamily: FONT, fontSize: '1.25rem', fontWeight: 700, color: 'var(--text)', margin: '16px 0 8px' }}>
          {name ? `${name} wants to shop together!` : 'Shop together!'}
        </h2>
        <p style={{ ...text.secondary, margin: showLeave ? '0 0 12px' : '0 0 24px', lineHeight: 1.5 }}>
          You'll share one shopping list — items either of you add will show up for both of you.
        </p>
        <div aria-live="polite">
          {showLeave && (
            <p style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)', margin: '0 0 24px', lineHeight: 1.5 }}>
              {LEAVE_LINE}
            </p>
          )}
        </div>
        {retryError && (
          <p role="alert" style={{ ...text.error, fontSize: FONT_SM, margin: '0 0 16px', lineHeight: 1.5 }}>
            {retryError}
          </p>
        )}
        <button
          onClick={join}
          disabled={joinDisabled}
          aria-disabled={joinDisabled}
          style={{ backgroundColor: 'var(--brand)', color: '#fff', border: 'none', borderRadius: '10px', padding: '14px 0', minHeight: '48px', fontFamily: FONT, fontSize: FONT_BASE, fontWeight: 600, cursor: joinDisabled ? 'default' : 'pointer', opacity: joinDisabled ? 0.6 : 1, width: '100%', marginBottom: '12px' }}
        >
          Shop together{name ? ` with ${name}` : ''}
        </button>
        <button
          onClick={decline}
          disabled={busy}
          style={{ ...buttons.reset, ...text.secondary, padding: '8px', minHeight: '48px', width: '100%', cursor: busy ? 'default' : 'pointer' }}
        >
          {showLeave ? 'Keep my current list' : 'Start my own list'}
        </button>
      </div>
    </div>
  )
}
