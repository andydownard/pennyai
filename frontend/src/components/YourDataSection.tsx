import { useCallback, useEffect, useRef, useState } from 'react'
import type React from 'react'
import { fetchAPI, fetchAction } from '../api'
import { ConfirmModal } from './ConfirmModal'
import { SectionHeader } from './SectionHeader'
import { buttons, layout, pageStyles, text } from '../styles'

/** GET /api/account/export: the file of the shopper's own data. */
interface AccountExport {
  status: 'none' | 'preparing' | 'ready'
  /** preparing: the server will also email the link. */
  will_email?: boolean
  /** ready: the link to the file. */
  download_url?: string
}

/** GET /api/account/delete: the alert's copy, written by the server from the
 * shopper's money, and the token that confirms exactly that alert. */
interface DeleteTerms {
  notice: string
  confirm: string
}

/** While the file is made, ask again every EXPORT_POLL_MS for EXPORT_MAX_POLLS
 * times (about a minute), then every EXPORT_SLOW_POLL_MS until it is ready. */
export const EXPORT_POLL_MS = 3000
export const EXPORT_MAX_POLLS = 20
export const EXPORT_SLOW_POLL_MS = 30_000

const FAILED = 'Something went wrong. Try again.'

const neutralButton: React.CSSProperties = {
  ...buttons.destructive,
  ...layout.rowCenter,
  gap: '8px',
  minHeight: '44px',
  boxSizing: 'border-box',
  fontWeight: 600,
  color: 'var(--text)',
  backgroundColor: 'var(--bg)',
  border: '1px solid var(--border)',
  textDecoration: 'none',
}

const iconProps = {
  width: 18, height: 18, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', strokeWidth: 2,
  strokeLinecap: 'round' as const, strokeLinejoin: 'round' as const, 'aria-hidden': true,
}

function DownloadIcon() {
  return <svg {...iconProps}><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" /><polyline points="7 10 12 15 17 10" /><line x1="12" y1="15" x2="12" y2="3" /></svg>
}

function MailIcon() {
  return <svg {...iconProps}><path d="M4 4h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z" /><polyline points="22,6 12,13 2,6" /></svg>
}

/**
 * Your data, at the foot of Penny settings: Download my data and Delete my
 * account (build requirement 6). The server makes the file and writes what
 * the delete alert says; this section shows what it answers.
 */
export function YourDataSection({ showToast, onAccountDeleted }: {
  showToast: (msg: string, type?: 'success' | 'error') => void
  /** Called once the server has deleted the account: sign out. */
  onAccountDeleted: () => void
}) {
  const [file, setFile] = useState<AccountExport>({ status: 'none' })
  const [terms, setTerms] = useState<DeleteTerms | null>(null)
  const [busy, setBusy] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const busyRef = useRef(false)

  const loadFile = useCallback(async () => {
    const data = await fetchAPI<AccountExport>('/api/account/export')
    if (data) setFile(data)
  }, [])

  useEffect(() => { void loadFile() }, [loadFile])

  // While the file is made, ask again every few seconds for about a minute,
  // then every half minute until it is ready.
  const preparing = file.status === 'preparing'
  useEffect(() => {
    if (!preparing) return
    let polls = 0
    let timer: ReturnType<typeof setTimeout>
    const next = () => {
      timer = setTimeout(() => {
        polls += 1
        void loadFile()
        next()
      }, polls < EXPORT_MAX_POLLS ? EXPORT_POLL_MS : EXPORT_SLOW_POLL_MS)
    }
    next()
    return () => clearTimeout(timer)
  }, [preparing, loadFile])

  // One request per tap: a tap while a request runs sends nothing.
  const post = async (url: string, body: object, readBody = false) => {
    if (busyRef.current) return null
    busyRef.current = true
    setBusy(true)
    try {
      return await fetchAction(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }, { readBody })
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  // The answer is the file's state. A 401 is the session-expired handler's to
  // announce.
  const requestFile = async () => {
    const r = await post('/api/account/export', {}, true)
    const data = r?.data as AccountExport | undefined
    if (r?.ok && data?.status) setFile(data)
    else if (r?.ok) await loadFile()
    else if (r && r.status !== 401) showToast(FAILED, 'error')
  }

  // The server writes the alert from the shopper's money as it stands, and the
  // delete goes through only while that alert still holds for this account.
  const askDelete = async () => {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    try {
      const r = await fetchAction('/api/account/delete', undefined, { readBody: true })
      const data = r.data as DeleteTerms | undefined
      if (r.ok && data?.notice && data.confirm) setTerms(data)
      else if (r.status !== 401) showToast(FAILED, 'error')
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  // 409: the money changed, or another account signed in here, since the
  // alert opened; the server says so and nothing is deleted.
  const confirmDelete = async () => {
    const confirm = terms?.confirm
    setTerms(null)
    if (!confirm) return
    setDeleting(true)
    const r = await post('/api/account/delete', { confirm })
    if (r?.ok) {
      onAccountDeleted()
      return
    }
    setDeleting(false)
    if (r?.status === 409) showToast(r.error || FAILED, 'error')
    else if (r && r.status !== 401) showToast(FAILED, 'error')
  }

  return (
    <section aria-label="Your data" style={{ display: 'flex', flexDirection: 'column', gap: '12px' }}>
      <SectionHeader label="Your data" marginBottom="0" />
      {file.status === 'ready' && file.download_url ? (
        <a href={file.download_url} download style={neutralButton}><DownloadIcon />Download ready</a>
      ) : preparing ? (
        <div role="status" style={{ ...pageStyles.settingsCard, cursor: 'default', minHeight: '44px', boxSizing: 'border-box' }}>
          <span style={{ display: 'flex', color: 'var(--brand)' }}>{file.will_email ? <MailIcon /> : <DownloadIcon />}</span>
          <span style={{ ...text.body, flex: 1 }}>{file.will_email ? "Preparing your file. We'll email it to you." : 'Preparing your file.'}</span>
        </div>
      ) : (
        <button type="button" onClick={requestFile} disabled={busy} style={neutralButton}><DownloadIcon />Download my data</button>
      )}
      <button type="button" onClick={askDelete} disabled={busy} style={{ ...buttons.destructive, minHeight: '44px', fontWeight: 600 }}>
        {deleting ? 'Deleting your account…' : 'Delete my account'}
      </button>
      <ConfirmModal
        open={terms !== null}
        title="Delete your account?"
        message={terms?.notice}
        confirmLabel="Delete"
        destructive
        onConfirm={confirmDelete}
        onCancel={() => setTerms(null)}
      />
    </section>
  )
}
