import { useRef, useState } from 'react'
import { fetchAPI, fetchAction } from '../api'

const DISMISS_KEY = 'nps_dismissed_at'
const DISMISS_DAYS = 90

/**
 * The NPS question, asked once per session right after a receipt has been
 * read (the "done" moment), never on app open. The server decides when it is
 * due (/api/nps/check, NPS_INTERVAL_DAYS); a dismissal is persisted locally
 * and on the server.
 */
export function useNpsPrompt(showToast: (msg: string, type?: 'success' | 'error') => void) {
  const [showNPS, setShowNPS] = useState(false)
  const askedRef = useRef(false)

  const askAfterReceipt = async () => {
    if (askedRef.current) return
    askedRef.current = true
    try {
      const at = Number(localStorage.getItem(DISMISS_KEY) || '0')
      if (at && Date.now() - at < DISMISS_DAYS * 86400000) return
    } catch { /* storage unavailable: let the server decide */ }
    const data = await fetchAPI('/api/nps/check').catch(() => null)
    if (data && !Array.isArray(data) && (data as { show_nps?: boolean }).show_nps) setShowNPS(true)
  }

  const remember = () => { try { localStorage.setItem(DISMISS_KEY, Date.now().toString()) } catch { /* ignore */ } }

  const submitNPS = async (score: number, comment: string) => {
    const r = await fetchAction('/api/nps', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ score, comment }),
    })
    if (r.ok) {
      setShowNPS(false)
      remember()
      showToast('Thanks for your feedback!')
    } else if (r.status !== 401) {
      showToast("Couldn't save your answer. Try again.", 'error')
    }
  }

  const closeNPS = () => {
    setShowNPS(false)
    remember()
    fetchAPI('/api/nps/dismiss', { method: 'POST' }).catch(() => {})
  }

  return { showNPS, askAfterReceipt, submitNPS, closeNPS }
}
