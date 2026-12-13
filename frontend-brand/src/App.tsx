import { useState, useEffect, useCallback, useRef } from 'react'
import { saveFieldError } from './fieldSave'
import { parseDollarsToCents, tidyDollars, DOLLARS_HINT, formatCents } from './money'
import {
  statementRow, formatWhen, billingLine, campaignBanner, paymentNotice, resultFigures, swapPreview,
  type StatementLine, type Results, type BannerTone, type Banner, type DepositState,
} from './campaign'
import { countText, rateText } from './counts'
import { attemptFor, clearAttempt, sessionStore } from './depositAttempt'

// =============================================================================
// DESIGN TOKENS
// =============================================================================

const BRAND = '#35644F'
const BRAND_LIGHT = '#EEF7F2'
const TEXT = '#1A1A1A'
const TEXT_SEC = '#666'
const TEXT_TER = '#707070'
const BORDER = '#E0E0E0'
const WHITE = '#FFF'
const BG = '#FAFAFA'
const ERROR = '#D32F2F'
const FONT = "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif"
// Notice colors, from the Groflo design tokens (each pair meets WCAG AA).
const SUCCESS = '#276749'
const NOTICE: Record<BannerTone, { fg: string; bg: string; border: string }> = {
  success: { fg: SUCCESS, bg: '#F0FFF4', border: '#F0FFF4' },
  neutral: { fg: TEXT, bg: WHITE, border: BORDER },
  info: { fg: '#1E40AF', bg: '#DBEAFE', border: '#DBEAFE' },
  warning: { fg: '#92400E', bg: '#FEF3C7', border: '#FEF3C7' },
  error: { fg: ERROR, bg: '#FEF2F2', border: '#FEF2F2' },
}

// =============================================================================
// TYPES
// =============================================================================

interface BrandUser {
  brand_user_id: number
  email: string
  company_name: string
  verified: boolean
  verify_email_sent?: boolean
  badge: string
  balance_cents: number
  created_at: string
  has_logo?: boolean
  can_submit_feedback?: boolean
}

interface Deal {
  id: number
  competitor_product: string
  offer_brand: string
  offer_product: string
  discount_cents: number
  daily_budget_cents: number
  budget_spent_cents: number
  budget_reserved_cents: number // held for fully_free swaps awaiting a receipt
  status: string
  starts_at: string
  ends_at: string
  deal_type: string
  // Shopper counts are null when the server withholds them (under 5 shoppers).
  offered: number | null
  accepted: number | null
  declined: number | null
  accept_rate: number | null
  created_at: string
  review_status?: string
  review_note?: string
  offer_size?: string
  competitor_size?: string
  offer_price_cents?: number
  competitor_price_cents?: number
}

// Shopper counts are null when the server withholds them (under 5 shoppers).
interface DashboardData {
  total_deals: number
  active_deals: number
  total_swaps: number | null
  total_accepted: number | null
  total_declined: number | null
  accept_rate: number | null
  total_spent_cents: number
  balance_cents: number
  daily: { date: string; offered: number | null; accepted: number | null }[]
  verified_purchases: number | null
  pending_claims: number | null
  purchase_rate: number | null
}

// GET /brand/funding: the brand's money as the server's ledger adds it up.
// One pool for all the brand's deals.
interface Funding {
  collected_cents: number
  spent_cents: number
  held_cents: number
  owed_cents: number
  available_cents: number
  fees_cents: number
  rebates_paid_cents: number
}

// GET /brand/statement?deal_id=N: one deal's money and results.
interface Statement extends Results {
  deal_id: number
  spent_cents: number
  held_cents: number
  swap_fee_cents: number
  hold_cap_cents: number
  funded: boolean // the brand's funds cover one fee plus one hold
  paused_for_funds: boolean
  out_of_budget: boolean // the deal's budget has no room for one more swap
  receipt_by: string // RFC 3339: the receipt deadline a shopper who swaps now is given
  lines: StatementLine[]
}

// A ledger row adds to the balance (deposit, released hold) or takes from it.
function isCredit(type: string): boolean {
  return type === 'deposit' || type === 'hold_release'
}

interface Transaction {
  id: number
  type: string
  amount_cents: number
  description: string
  stripe_id: string
  created_at: string
}

// A day's counts are null when the server withholds them (under 5 shoppers).
interface DealPerformanceDay {
  date: string
  impressions: number | null
  accepts: number | null
  declines: number | null
  revenue_cents: number | null
  verified_count: number | null
}

interface OptimizationRec {
  title: string
  description: string
  priority: string
  action: string
}

interface DeclineReason {
  reason: string
  count: number | null // null: under 5 shoppers, withheld
}

type Screen = 'landing' | 'login' | 'register' | 'dashboard' | 'deals' | 'create-deal' | 'deal-detail' | 'intel' | 'transactions' | 'deposit' | 'account'

// =============================================================================
// API HELPERS
// =============================================================================

// ApiError carries the HTTP status so a 401 can be told apart from other failures.
class ApiError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

// onAuthLost is set while a brand is signed in. A 401 on a request made during
// that session sends the portal back to the sign-in screen. Each request keeps
// the handler current when it started, so a late 401 from an old session never
// signs out the next one.
let onAuthLost: (() => void) | null = null

// signedInBrand is the brand the portal is showing. Every signed-in brand API
// reply names its brand (X-Groflo-Brand). A reply for another brand, because
// another account signed in on this browser, is dropped and the portal starts
// over at sign-in, so one brand's data never shows under another's.
let signedInBrand: string | null = null

async function api<T>(path: string, opts?: RequestInit): Promise<T> {
  const lost = onAuthLost
  const brand = signedInBrand
  let res: Response
  try {
    res = await fetch(path, {
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      ...opts,
    })
  } catch {
    throw new ApiError('Could not reach Groflo. Check your connection.', 0)
  }
  const replyBrand = res.headers.get('X-Groflo-Brand')
  if (brand && replyBrand && replyBrand !== brand) {
    lost?.()
    throw new ApiError('Another account signed in on this browser. Sign in again.', 401)
  }
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    if (res.status === 401) lost?.()
    throw new ApiError(body.error || `Request failed (${res.status})`, res.status)
  }
  return res.json()
}

// budgetUsed is what a deal's budget has taken: what it spent plus what
// fully_free swaps hold until their receipts (the server counts both before
// it takes another swap).
function budgetUsed(d: Deal): number {
  return d.budget_spent_cents + (d.budget_reserved_cents || 0)
}

function errorText(err: unknown): string {
  return err instanceof Error && err.message ? err.message : 'Something went wrong.'
}

// Root remounts App on sign-out or when the session ends, so nothing from the
// old session (password, deals, balance) stays in memory, and any response
// still in flight lands on the unmounted App and is dropped.
export function Root() {
  const [run, setRun] = useState<{ n: number; signedOut: Screen }>({ n: 0, signedOut: 'landing' })
  const onSignedOut = useCallback((next: Screen) => setRun(r => ({ n: r.n + 1, signedOut: next })), [])
  return <App key={run.n} signedOutScreen={run.signedOut} onSignedOut={onSignedOut} />
}

// =============================================================================
// APP
// =============================================================================

export function App({ signedOutScreen, onSignedOut }: { signedOutScreen: Screen; onSignedOut: (next: Screen) => void }) {
  const [screen, setScreen] = useState<Screen>('landing')
  const [user, setUser] = useState<BrandUser | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  // A failed load or action on a signed-in screen; Try again reloads it.
  const [loadError, setLoadError] = useState('')
  const [reloadKey, setReloadKey] = useState(0)
  const [bootError, setBootError] = useState('')
  const [bootKey, setBootKey] = useState(0)
  // '' while signed in normally, 'pending' while signing out, else the error.
  const [signOut, setSignOut] = useState('')
  const [resendMsg, setResendMsg] = useState('')

  // While signed in, a 401 means the session ended, and a reply for another
  // brand means another account signed in on this browser: start over at
  // sign-in either way.
  useEffect(() => {
    if (!user) return
    const handler = () => { if (onAuthLost === handler) onSignedOut('login') }
    onAuthLost = handler
    signedInBrand = String(user.brand_user_id)
    return () => {
      if (onAuthLost === handler) {
        onAuthLost = null
        signedInBrand = null
      }
    }
  }, [user, onSignedOut])

  // Dashboard data
  const [dashboard, setDashboard] = useState<DashboardData | null>(null)
  const [deals, setDeals] = useState<Deal[]>([])
  const [dealsLoaded, setDealsLoaded] = useState(false)
  const [transactions, setTransactions] = useState<Transaction[]>([])
  const [funding, setFunding] = useState<Funding | null>(null)
  const [dashDays, setDashDays] = useState(30)

  // Deal detail
  const [selectedDealId, setSelectedDealId] = useState<number | null>(null)
  const [statement, setStatement] = useState<Statement | null>(null)
  // A deposit just made for a deal: confirming until the server says it is
  // credited (GET /brand/deposit-status), then received.
  const [deposit, setDeposit] = useState<DepositState | null>(null)
  const [pausing, setPausing] = useState(false)
  const pauseBusy = useRef(false)
  const [dealPerf, setDealPerf] = useState<DealPerformanceDay[]>([])
  const [dealRecs, setDealRecs] = useState<OptimizationRec[]>([])
  const [dealDeclineReasons, setDealDeclineReasons] = useState<DeclineReason[]>([])
  const [dealDetailLoading, setDealDetailLoading] = useState(false)

  // Deal editing
  const [editingBudget, setEditingBudget] = useState(false)
  const [editBudgetVal, setEditBudgetVal] = useState('')
  const [editingDiscount, setEditingDiscount] = useState(false)
  const [editDiscountVal, setEditDiscountVal] = useState('')
  const [editSaving, setEditSaving] = useState(false)
  const [editError, setEditError] = useState<{ field: string; msg: string } | null>(null)

  // Deals filter
  const [dealFilter, setDealFilter] = useState<'all' | 'active' | 'pending_review' | 'paused'>('all')

  // Mobile nav
  const [navOpen, setNavOpen] = useState(false)

  // Logo upload
  const logoInputRef = useRef<HTMLInputElement>(null)
  const handleLogoUpload = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    if (file.size > 500 * 1024) {
      setError('Logo must be under 500KB')
      return
    }
    const reader = new FileReader()
    reader.onload = async () => {
      const dataUrl = reader.result as string
      try {
        const res = await fetch('/brand/logo', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          credentials: 'include',
          body: JSON.stringify({ image: dataUrl }),
        })
        if (res.ok) {
          // Refresh user to get has_logo=true
          const me = await api<BrandUser>('/brand/me')
          setUser(me)
        } else {
          const data = await res.json().catch(() => null)
          setError(data?.error || 'Failed to upload logo')
        }
      } catch {
        setError('Failed to upload logo')
      }
    }
    reader.onerror = () => {
      setError('Failed to read logo file — try again')
      if (logoInputRef.current) logoInputRef.current.value = ''
    }
    reader.readAsDataURL(file)
    e.target.value = ''
  }

  // Form state
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [companyName, setCompanyName] = useState('')

  // Auth check on mount + Stripe redirect detection
  useEffect(() => {
    const params = new URLSearchParams(window.location.search)
    const depositStatus = params.get('deposit')
    // Checkout started on a deal's page returns to that page, naming the
    // attempt so the page can wait for the server to confirm that deposit.
    const dealParam = params.get('deal_id') || ''
    const depositDealId = /^\d{1,9}$/.test(dealParam) ? Number(dealParam) : 0
    const attempt = params.get('attempt') || ''

    setBootError('')
    setLoading(true)
    api<BrandUser>('/brand/me')
      .then(u => {
        setUser(u)
        if (depositStatus === 'success' && attempt) {
          // Stripe took the payment: this attempt is done (a new deposit gets
          // a new key) and its credit is confirmed by the server, not the URL.
          clearAttempt(sessionStore(), attempt)
        }
        if (depositStatus && depositDealId > 0) {
          if (depositStatus === 'success' && attempt) setDeposit({ dealId: depositDealId, key: attempt, status: 'confirming' })
          openDealDetail(depositDealId)
          window.history.replaceState({}, '', window.location.pathname)
        } else if (depositStatus === 'success') {
          setScreen('transactions')
          // Clean URL
          window.history.replaceState({}, '', window.location.pathname)
        } else if (depositStatus === 'cancel') {
          setScreen('deposit')
          window.history.replaceState({}, '', window.location.pathname)
        } else {
          setScreen('dashboard')
        }
      })
      .catch(err => {
        if (err instanceof ApiError && err.status === 401) {
          // Not signed in (or the session ended): show the sign-in path.
          if (depositStatus) {
            window.history.replaceState({}, '', window.location.pathname)
          }
          setScreen(signedOutScreen)
        } else {
          setBootError(errorText(err))
        }
      })
      .finally(() => setLoading(false))
  }, [bootKey, signedOutScreen])

  // latest lets only the newest answer for each kind of data write state, so
  // a slow, older answer never overwrites a newer one (a reload racing a
  // pause, say). It resolves once that answer is applied or dropped, so a
  // caller can wait for its refresh.
  const seq = useRef<Record<string, number>>({})
  const latest = useCallback(<T,>(kind: string, req: Promise<T>, apply: (v: T) => void): Promise<void> => {
    const n = (seq.current[kind] = (seq.current[kind] || 0) + 1)
    return req.then(
      v => { if (seq.current[kind] === n) apply(v) },
      err => { if (seq.current[kind] === n) setLoadError(errorText(err)) },
    )
  }, [])

  // Load dashboard data when screen changes
  const loadDeals = useCallback(
    () => latest('deals', api<Deal[]>('/brand/deals'), d => { setDeals(d); setDealsLoaded(true) }),
    [latest])
  const loadFunding = useCallback(() => latest('funding', api<Funding>('/brand/funding'), setFunding), [latest])
  const loadStatement = useCallback(
    (dealId: number) => latest('statement', api<Statement>(`/brand/statement?deal_id=${dealId}`), setStatement),
    [latest])
  // refreshDeal reloads all the deal page shows and resolves once it is applied.
  const refreshDeal = useCallback(
    (dealId: number) => Promise.all([loadDeals(), loadFunding(), loadStatement(dealId)]).then(() => undefined),
    [loadDeals, loadFunding, loadStatement])

  const loadDashboard = useCallback(() => {
    if (!user) return
    setLoadError('')
    latest('dashboard', api<DashboardData>(`/brand/dashboard?days=${dashDays}`), setDashboard)
    loadDeals()
  }, [user, dashDays, latest, loadDeals])

  // An error belongs to the screen it happened on, and so does a payment notice.
  useEffect(() => {
    setLoadError('')
    if (screen !== 'deal-detail') setDeposit(null)
  }, [screen])

  useEffect(() => {
    if (!user) return
    if (screen === 'dashboard' || screen === 'deals') loadDashboard()
    if (screen === 'transactions') {
      setLoadError('')
      latest('transactions', api<Transaction[]>('/brand/transactions'), setTransactions)
      loadFunding()
    }
    if (screen === 'deal-detail' && selectedDealId !== null) refreshDeal(selectedDealId)
  }, [screen, user, latest, loadDashboard, loadFunding, refreshDeal, selectedDealId, reloadKey])

  // While a deposit is confirming, ask the server about that deposit (and
  // refresh the funds) every 3 seconds, every 15 after two minutes, until it
  // is credited. "Payment received" is only ever the server's word.
  const depositKey = deposit && deposit.status !== 'received' ? deposit.key : ''
  useEffect(() => {
    if (!depositKey || !deposit) return
    const { dealId } = deposit
    let stopped = false
    let tries = 0
    let timer = 0
    const check = async () => {
      tries++
      try {
        const s = await api<{ status: string; amount_cents: number }>(`/brand/deposit-status?key=${encodeURIComponent(depositKey)}`)
        if (stopped) return
        if (s.status === 'credited') {
          await refreshDeal(dealId)
          if (!stopped) setDeposit(d => (d && d.key === depositKey ? { ...d, status: 'received', amountCents: s.amount_cents } : d))
          return
        }
        loadFunding()
      } catch {
        // Try again; a 401 has already signed the portal out.
      }
      if (stopped) return
      if (tries === 40) setDeposit(d => (d && d.key === depositKey ? { ...d, status: 'slow' } : d))
      timer = window.setTimeout(check, tries < 40 ? 3000 : 15000)
    }
    timer = window.setTimeout(check, 0)
    return () => { stopped = true; window.clearTimeout(timer) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [depositKey])

  // Load deal detail data
  // Each detail load gets a number; only the newest one may write state, so a
  // slow answer for an earlier deal never shows under the current one.
  const detailReq = useRef(0)
  const openDealDetail = useCallback((dealId: number) => {
    const req = ++detailReq.current
    setSelectedDealId(dealId)
    setDealPerf([])
    setDealRecs([])
    setDealDeclineReasons([])
    setEditingBudget(false)
    setEditingDiscount(false)
    setEditError(null)
    setDealDetailLoading(true)
    setLoadError('')
    setScreen('deal-detail')
    Promise.all([
      api<{ performance: DealPerformanceDay[] }>(`/brand/deal-performance/${dealId}`),
      api<{ recommendations: OptimizationRec[]; decline_reasons: DeclineReason[] }>(`/brand/optimize/${dealId}`),
    ]).then(([perf, opt]) => {
      if (req !== detailReq.current) return
      setDealPerf(perf.performance || [])
      setDealRecs(opt.recommendations || [])
      setDealDeclineReasons(opt.decline_reasons || [])
    }).catch(err => { if (req === detailReq.current) setLoadError(errorText(err)) })
      .finally(() => { if (req === detailReq.current) setDealDetailLoading(false) })
  }, [])

  const retryLoad = () => {
    setLoadError('')
    if (screen === 'deal-detail' && selectedDealId !== null) openDealDetail(selectedDealId)
    setReloadKey(k => k + 1)
  }

  // dealAction runs a pause, resume or delete and reloads; a refusal is shown.
  const dealAction = async (run: () => Promise<unknown>, after?: () => void) => {
    try {
      await run()
      after?.()
      loadDashboard()
    } catch (err) {
      setLoadError(errorText(err))
    }
  }

  // Pause new swaps, or resume them, from the deal's page. The button stays
  // busy until the deal, its statement and the funds are reloaded, so it
  // never shows (or sends) a stale status.
  const togglePause = async (deal: Deal) => {
    if (pauseBusy.current) return
    pauseBusy.current = true
    setPausing(true)
    try {
      await api(`/brand/deals/${deal.id}`, { method: 'PUT', body: JSON.stringify({ status: deal.status === 'paused' ? 'active' : 'paused' }) })
      await refreshDeal(deal.id)
    } catch (err) {
      setLoadError(errorText(err))
    } finally {
      pauseBusy.current = false
      setPausing(false)
    }
  }

  const saveDealField = useCallback(async (dealId: number, field: string, value: number) => {
    setEditSaving(true)
    setEditError(null)
    // A refusal (for example the budget floor) is shown beside the field as
    // the server wrote it, and the editor stays open so the brand can fix it.
    const msg = await saveFieldError(() => api(`/brand/deals/${dealId}`, { method: 'PUT', body: JSON.stringify({ [field]: value }) }))
    setEditSaving(false)
    if (msg) {
      setEditError({ field, msg })
      return
    }
    // Reload the deal and its statement: the discount is the hold one swap takes.
    setReloadKey(k => k + 1)
    setEditingBudget(false)
    setEditingDiscount(false)
  }, [])

  // saveDollarField saves a typed dollar amount only when it reads exactly.
  const saveDollarField = (dealId: number, field: string, typed: string) => {
    const value = parseDollarsToCents(typed)
    if (value === null) {
      setEditError({ field, msg: `${DOLLARS_HINT}.` })
      return
    }
    saveDealField(dealId, field, value)
  }

  // Auth handlers
  const handleLogin = async (e: React.FormEvent) => {
    e.preventDefault()
    setError('')
    try {
      await api('/brand/login', {
        method: 'POST',
        body: JSON.stringify({ email, password }),
      })
      const u = await api<BrandUser>('/brand/me')
      setPassword('')
      setUser(u)
      setScreen('dashboard')
    } catch (err) {
      setError(errorText(err))
    }
  }

  const handleRegister = async (e: React.FormEvent) => {
    e.preventDefault()
    setError('')
    try {
      await api('/brand/register', {
        method: 'POST',
        body: JSON.stringify({ email, password, company_name: companyName }),
      })
      const u = await api<BrandUser>('/brand/me')
      setPassword('')
      setUser(u)
      setScreen('dashboard')
    } catch (err) {
      setError(errorText(err))
    }
  }

  // Sign-out remounts the whole portal (see Root), which drops every piece of
  // this session's state and ignores its late responses. While the server is
  // ending the session, and if it fails to, the portal stays locked: the
  // account's data is not shown again until sign-out succeeds or the page is
  // reloaded. A 401 means the session is already gone, which is success.
  const handleLogout = async () => {
    setSignOut('pending')
    try {
      await api('/brand/logout', { method: 'POST' })
      onSignedOut('landing')
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) onSignedOut('landing')
      else setSignOut(errorText(err))
    }
  }

  // Resend the verify email; the server limits and deduplicates it.
  const resendVerify = async () => {
    setResendMsg('Sending...')
    try {
      const r = await api<{ sent: boolean; already_verified?: boolean }>('/brand/verify/resend', { method: 'POST' })
      if (r.already_verified) {
        setResendMsg('')
        setUser(u => (u ? { ...u, verified: true } : u))
      } else {
        setResendMsg('Sent. Check your inbox.')
        setUser(u => (u ? { ...u, verify_email_sent: true } : u))
      }
    } catch (err) {
      setResendMsg(errorText(err))
    }
  }

  if (loading) {
    return <div style={{ display: 'flex', justifyContent: 'center', alignItems: 'center', height: '100vh', fontFamily: FONT, color: TEXT_SEC }}>Loading...</div>
  }

  if (signOut) {
    return (
      <div role={signOut === 'pending' ? 'status' : 'alert'} style={{ display: 'flex', flexDirection: 'column', gap: '12px', justifyContent: 'center', alignItems: 'center', height: '100vh', fontFamily: FONT, color: TEXT, padding: '0 16px', textAlign: 'center' }}>
        {signOut === 'pending' ? <div>Signing out...</div> : (
          <>
            <div>We could not sign you out: {signOut}</div>
            <div style={{ color: TEXT_SEC, fontSize: '14px' }}>Your account stays hidden until sign-out finishes.</div>
            <button onClick={handleLogout} style={primaryBtn}>Try again</button>
          </>
        )}
      </div>
    )
  }

  if (bootError) {
    return (
      <div role="alert" style={{ display: 'flex', flexDirection: 'column', gap: '12px', justifyContent: 'center', alignItems: 'center', height: '100vh', fontFamily: FONT, color: TEXT }}>
        <div>{bootError}</div>
        <button onClick={() => setBootKey(k => k + 1)} style={primaryBtn}>Try again</button>
      </div>
    )
  }

  // ==========================================================================
  // LANDING PAGE
  // ==========================================================================
  if (screen === 'landing' || screen === 'login' || screen === 'register') {
    return (
      <div style={{ minHeight: '100vh', backgroundColor: BG }}>
        {/* Nav */}
        <nav style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', padding: '16px 24px', borderBottom: `1px solid ${BORDER}`, backgroundColor: WHITE }}>
          <div style={{ fontFamily: FONT, fontSize: '20px', fontWeight: 700, color: BRAND }}>Groflo <span style={{ fontWeight: 400, color: TEXT_SEC }}>for Brands</span></div>
          <div style={{ display: 'flex', gap: '12px' }}>
            <button onClick={() => { setScreen('login'); setError('') }} style={linkBtn}>Sign In</button>
            <button onClick={() => { setScreen('register'); setError('') }} style={primaryBtn}>Get Started</button>
          </div>
        </nav>

        {screen === 'landing' && (
          <>
            {/* Hero */}
            <div style={{ maxWidth: '800px', margin: '0 auto', padding: '80px 24px 48px', textAlign: 'center' }}>
              <div style={{ fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: BRAND, letterSpacing: '0.5px', textTransform: 'uppercase', marginBottom: '16px' }}>Penny Swaps for Brands</div>
              <h1 style={{ fontFamily: FONT, fontSize: '48px', fontWeight: 700, color: TEXT, lineHeight: 1.2 }}>
                Put your product on<br />every grocery list
              </h1>
              <p style={{ fontFamily: FONT, fontSize: '20px', color: TEXT_SEC, marginTop: '16px', lineHeight: 1.6 }}>
                When a Groflo shopper adds a competitor item, Penny suggests your product as a smart swap.
                Pay only when they accept.
              </p>
              <div style={{ display: 'flex', gap: '12px', justifyContent: 'center', marginTop: '32px', flexWrap: 'wrap' }}>
                <button onClick={() => { setScreen('register'); setError('') }} style={{ ...primaryBtn, fontSize: '18px', padding: '14px 32px' }}>
                  Create Your First Deal
                </button>
                <button onClick={() => { const el = document.getElementById('how-it-works'); el?.scrollIntoView({ behavior: 'smooth' }) }} style={{ ...secondaryBtn, fontSize: '18px', padding: '14px 32px' }}>
                  See How It Works
                </button>
              </div>
            </div>

            {/* Social proof strip */}
            <div style={{ backgroundColor: BRAND_LIGHT, padding: '16px 24px', textAlign: 'center', borderTop: `1px solid ${BORDER}`, borderBottom: `1px solid ${BORDER}` }}>
              <div style={{ fontFamily: FONT, fontSize: '14px', color: BRAND, fontWeight: 600 }}>
                Founding brand pricing: <span style={{ textDecoration: 'line-through', opacity: 0.6 }}>$1.50</span> $1.00/swap &mdash; first 10 brands only
              </div>
            </div>

            {/* Value props */}
            <div style={{ maxWidth: '800px', margin: '0 auto', padding: '48px 24px' }}>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '24px', textAlign: 'left' }}>
                {[
                  { icon: '$', title: 'Pay per swap', desc: 'Only pay when a shopper accepts your product. No impression fees, no minimums.' },
                  { icon: '\u2261', title: 'Competitive intel', desc: 'See which products shoppers swap away from in your category — free for all brands.' },
                  { icon: '\u2197', title: 'Real-time analytics', desc: 'Track acceptance rates, decline reasons, and ROI with daily performance data.' },
                  { icon: '\u2713', title: 'Receipt-verified', desc: 'Know exactly how many swaps converted to actual purchases via receipt scanning.' },
                  { icon: '\u26A1', title: 'Self-serve', desc: 'Create deals in minutes. No sales calls, no contracts. Pause or cancel anytime.' },
                  { icon: '\u2605', title: 'AI-optimized', desc: 'Penny learns which shoppers are most likely to accept your swap — higher ROI over time.' },
                ].map(v => (
                  <div key={v.title} style={{ padding: '24px', backgroundColor: WHITE, borderRadius: '12px', border: `1px solid ${BORDER}` }}>
                    <div style={{ width: '36px', height: '36px', borderRadius: '8px', backgroundColor: BRAND_LIGHT, display: 'flex', alignItems: 'center', justifyContent: 'center', fontFamily: FONT, fontSize: '18px', color: BRAND, fontWeight: 700, marginBottom: '12px' }}>{v.icon}</div>
                    <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT }}>{v.title}</div>
                    <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC, marginTop: '8px', lineHeight: 1.5 }}>{v.desc}</div>
                  </div>
                ))}
              </div>
            </div>

            {/* How it works */}
            <div id="how-it-works" style={{ backgroundColor: WHITE, padding: '48px 24px', borderTop: `1px solid ${BORDER}` }}>
              <div style={{ maxWidth: '800px', margin: '0 auto' }}>
                <h2 style={{ fontFamily: FONT, fontSize: '28px', fontWeight: 700, color: TEXT, textAlign: 'center', marginBottom: '40px' }}>How Penny Swaps Work</h2>
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(200px, 1fr))', gap: '32px' }}>
                  {[
                    { step: '1', title: 'Shopper adds a competitor item', desc: '"Add Heinz Ketchup to my list"' },
                    { step: '2', title: 'Penny suggests your product', desc: '"Want to try Sir Kensington\'s? Save $1.50"' },
                    { step: '3', title: 'Shopper taps Swap or No Thanks', desc: 'Your budget is only charged on acceptance' },
                    { step: '4', title: 'Receipt verifies the purchase', desc: 'You get proof they actually bought it' },
                  ].map(s => (
                    <div key={s.step} style={{ textAlign: 'center' }}>
                      <div style={{ width: '40px', height: '40px', borderRadius: '50%', backgroundColor: BRAND, color: WHITE, fontFamily: FONT, fontSize: '18px', fontWeight: 700, display: 'flex', alignItems: 'center', justifyContent: 'center', margin: '0 auto 12px' }}>{s.step}</div>
                      <div style={{ fontFamily: FONT, fontSize: '15px', fontWeight: 600, color: TEXT }}>{s.title}</div>
                      <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '6px', lineHeight: 1.5, fontStyle: 'italic' }}>{s.desc}</div>
                    </div>
                  ))}
                </div>
              </div>
            </div>

            {/* Pricing */}
            <div style={{ maxWidth: '800px', margin: '0 auto', padding: '48px 24px', textAlign: 'center' }}>
              <h2 style={{ fontFamily: FONT, fontSize: '28px', fontWeight: 700, color: TEXT, marginBottom: '8px' }}>Simple, Transparent Pricing</h2>
              <p style={{ fontFamily: FONT, fontSize: '16px', color: TEXT_SEC, marginBottom: '32px' }}>No setup fees. No monthly minimums. Pre-fund your account and pay per accepted swap.</p>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '16px' }}>
                {[
                  { tier: 'Economy', price: '$1.00', desc: 'Staples & basics (bread, milk, eggs)', color: BRAND_LIGHT },
                  { tier: 'Standard', price: '$1.50', desc: 'Condiments, snacks, beverages', color: BRAND_LIGHT },
                ].map(t => (
                  <div key={t.tier} style={{ padding: '24px', backgroundColor: WHITE, borderRadius: '12px', border: `1px solid ${BORDER}` }}>
                    <div style={{ fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: BRAND, textTransform: 'uppercase', letterSpacing: '0.5px' }}>{t.tier}</div>
                    <div style={{ fontFamily: FONT, fontSize: '32px', fontWeight: 700, color: TEXT, margin: '8px 0' }}>{t.price}<span style={{ fontSize: '14px', fontWeight: 400, color: TEXT_SEC }}>/swap</span></div>
                    <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, lineHeight: 1.4 }}>{t.desc}</div>
                  </div>
                ))}
              </div>
            </div>

            {/* CTA */}
            <div style={{ backgroundColor: BRAND, padding: '48px 24px', textAlign: 'center' }}>
              <h2 style={{ fontFamily: FONT, fontSize: '28px', fontWeight: 700, color: WHITE, marginBottom: '12px' }}>Ready to reach more shoppers?</h2>
              <p style={{ fontFamily: FONT, fontSize: '16px', color: 'rgba(255,255,255,0.8)', marginBottom: '24px' }}>Create your first deal in under 5 minutes. No credit card required to start.</p>
              <button onClick={() => { setScreen('register'); setError('') }} style={{ backgroundColor: WHITE, color: BRAND, border: 'none', borderRadius: '8px', fontFamily: FONT, fontSize: '18px', fontWeight: 600, cursor: 'pointer', padding: '14px 32px' }}>
                Get Started Free
              </button>
            </div>

            {/* Footer */}
            <div style={{ padding: '24px', textAlign: 'center', fontFamily: FONT, fontSize: '13px', color: TEXT_SEC }}>
              Groflo, Inc. &mdash; The AI shopping list for families
            </div>
          </>
        )}

        {/* Login / Register forms */}
        {(screen === 'login' || screen === 'register') && (
          <div style={{ maxWidth: '400px', margin: '0 auto', padding: '48px 24px' }}>
            <h2 style={{ fontFamily: FONT, fontSize: '24px', fontWeight: 600, color: TEXT, marginBottom: '24px' }}>
              {screen === 'login' ? 'Sign in to your account' : 'Create your brand account'}
            </h2>
            {error && <div style={{ fontFamily: FONT, fontSize: '14px', color: ERROR, padding: '12px', backgroundColor: '#FFEBEE', borderRadius: '8px', marginBottom: '16px' }}>{error}</div>}
            <form onSubmit={screen === 'login' ? handleLogin : handleRegister}>
              {screen === 'register' && (
                <div style={{ marginBottom: '16px' }}>
                  <label htmlFor="field-company-name" style={labelStyle}>Company Name</label>
                  <input id="field-company-name" type="text" value={companyName} onChange={e => setCompanyName(e.target.value)} required style={inputStyle} placeholder="Your brand or company" />
                </div>
              )}
              <div style={{ marginBottom: '16px' }}>
                <label htmlFor="field-email" style={labelStyle}>Email</label>
                <input id="field-email" type="email" value={email} onChange={e => setEmail(e.target.value)} required style={inputStyle} placeholder="you@company.com" />
              </div>
              <div style={{ marginBottom: '24px' }}>
                <label htmlFor="field-password" style={labelStyle}>Password</label>
                <input id="field-password" type="password" value={password} onChange={e => setPassword(e.target.value)} required minLength={8} style={inputStyle} placeholder="8+ characters" />
              </div>
              <button type="submit" style={{ ...primaryBtn, width: '100%', padding: '12px' }}>
                {screen === 'login' ? 'Sign In' : 'Create Account'}
              </button>
            </form>
            <p style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC, marginTop: '16px', textAlign: 'center' }}>
              {screen === 'login' ? (
                <>Don't have an account? <button onClick={() => { setScreen('register'); setError('') }} style={{ ...linkBtn, fontSize: '14px' }}>Sign up</button></>
              ) : (
                <>Already have an account? <button onClick={() => { setScreen('login'); setError('') }} style={{ ...linkBtn, fontSize: '14px' }}>Sign in</button></>
              )}
            </p>
          </div>
        )}
      </div>
    )
  }

  // ==========================================================================
  // AUTHENTICATED VIEWS
  // ==========================================================================
  return (
    <div style={{ minHeight: '100vh', backgroundColor: BG }}>
      {/* Nav */}
      <nav style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', padding: '12px 24px', borderBottom: `1px solid ${BORDER}`, backgroundColor: WHITE, position: 'sticky', top: 0, zIndex: 10 }}>
        <div style={{ fontFamily: FONT, fontSize: '18px', fontWeight: 700, color: BRAND, cursor: 'pointer' }} onClick={() => { setScreen('dashboard'); setNavOpen(false) }}>
          Groflo <span style={{ fontWeight: 400, color: TEXT_SEC }}>for Brands</span>
        </div>
        {/* Desktop nav */}
        <div style={{ display: 'flex', gap: '16px', alignItems: 'center' }} className="brand-nav-desktop">
          <NavLink active={screen === 'dashboard'} onClick={() => setScreen('dashboard')}>Dashboard</NavLink>
          <NavLink active={screen === 'deals' || screen === 'create-deal' || screen === 'deal-detail'} onClick={() => setScreen('deals')}>Deals</NavLink>
          <NavLink active={screen === 'intel'} onClick={() => setScreen('intel')}>Intel</NavLink>
          <NavLink active={screen === 'transactions' || screen === 'deposit'} onClick={() => setScreen('transactions')}>Billing</NavLink>
          <NavLink active={screen === 'account'} onClick={() => setScreen('account')}>Account</NavLink>
          {user?.badge === 'founding' && <span style={{ fontFamily: FONT, fontSize: '10px', fontWeight: 700, color: WHITE, backgroundColor: '#FF9800', padding: '2px 6px', borderRadius: '4px' }}>FOUNDING BRAND</span>}
        </div>
        {/* Mobile hamburger */}
        <button onClick={() => setNavOpen(!navOpen)} aria-label="Menu" aria-expanded={navOpen} className="brand-nav-mobile-btn" style={{ background: 'none', border: 'none', cursor: 'pointer', padding: '8px', display: 'none' }}>
          <svg aria-hidden="true" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke={TEXT} strokeWidth="2" strokeLinecap="round"><line x1="3" y1="6" x2="21" y2="6"/><line x1="3" y1="12" x2="21" y2="12"/><line x1="3" y1="18" x2="21" y2="18"/></svg>
        </button>
      </nav>
      {/* Mobile nav dropdown */}
      {navOpen && (
        <div style={{ position: 'sticky', top: '49px', zIndex: 9, backgroundColor: WHITE, borderBottom: `1px solid ${BORDER}`, padding: '8px 24px', display: 'flex', flexDirection: 'column', gap: '4px' }} className="brand-nav-mobile-menu">
          {[
            { label: 'Dashboard', s: 'dashboard' as Screen, match: screen === 'dashboard' },
            { label: 'Deals', s: 'deals' as Screen, match: screen === 'deals' || screen === 'create-deal' || screen === 'deal-detail' },
            { label: 'Intel', s: 'intel' as Screen, match: screen === 'intel' },
            { label: 'Billing', s: 'transactions' as Screen, match: screen === 'transactions' || screen === 'deposit' },
            { label: 'Account', s: 'account' as Screen, match: screen === 'account' },
          ].map(n => (
            <button key={n.label} onClick={() => { setScreen(n.s); setNavOpen(false) }} style={{
              background: 'none', border: 'none', textAlign: 'left', padding: '10px 0',
              fontFamily: FONT, fontSize: '15px', fontWeight: n.match ? 600 : 400,
              color: n.match ? BRAND : TEXT, cursor: 'pointer', borderBottom: `1px solid ${BORDER}`,
            }}>{n.label}</button>
          ))}
        </div>
      )}

      <div style={{ maxWidth: '1000px', margin: '0 auto', padding: '24px' }}>
        {loadError && (
          <div role="alert" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '12px', fontFamily: FONT, fontSize: '14px', color: ERROR, padding: '12px', backgroundColor: '#FFEBEE', borderRadius: '8px', marginBottom: '16px' }}>
            <span>{loadError}</span>
            <button onClick={retryLoad} style={{ ...smallBtn, color: ERROR }}>Try again</button>
          </div>
        )}
        {/* ================================================================ */}
        {/* DASHBOARD */}
        {/* ================================================================ */}
        {screen === 'dashboard' && dashboard && (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: '8px' }}>
              <h1 style={h1Style}>Dashboard</h1>
              <div style={{ display: 'flex', gap: '6px', alignItems: 'center' }}>
                {[7, 14, 30, 90].map(d => (
                  <button key={d} onClick={() => setDashDays(d)} style={{
                    padding: '4px 10px', borderRadius: '6px', fontFamily: FONT, fontSize: '12px', fontWeight: 600,
                    cursor: 'pointer', border: `1px solid ${dashDays === d ? BRAND : BORDER}`,
                    backgroundColor: dashDays === d ? BRAND_LIGHT : 'transparent', color: dashDays === d ? BRAND : TEXT_SEC,
                  }}>{d}d</button>
                ))}
                <button onClick={() => window.open('/brand/export?type=swaps', '_blank')} style={{ ...smallBtn, marginLeft: '8px' }} title="Export CSV">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" style={{ verticalAlign: 'middle', marginRight: '4px' }}><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/></svg>
                  Export
                </button>
              </div>
            </div>

            {/* Competitive Intel Preview — above fold, FOMO hook */}
            <div style={{ ...cardStyle, marginTop: '16px', cursor: 'pointer', borderLeft: `4px solid ${BRAND}` }} onClick={() => setScreen('intel')}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                <div>
                  <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT }}>Competitive Swap Intel</div>
                  <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '4px' }}>See which products shoppers are swapping in your category. Free for all brands.</div>
                </div>
                <span style={{ fontFamily: FONT, fontSize: '24px', color: BRAND }}>→</span>
              </div>
            </div>

            {/* Purchase Funnel */}
            <div style={{ ...cardStyle, marginTop: '16px' }}>
              <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Purchase Funnel</div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '4px' }}>
                {[
                  { label: 'Offered', value: dashboard.total_swaps, color: '#E3F2FD' },
                  { label: 'Accepted', value: dashboard.total_accepted, color: BRAND_LIGHT },
                  { label: 'Purchased', value: dashboard.verified_purchases, color: BRAND },
                ].map((step, i, steps) => {
                  const maxVal = Math.max(...steps.map(s => s.value ?? 0), 1)
                  const width = Math.max((((step.value ?? 0) / maxVal) * 100), 8)
                  return (
                    <div key={step.label} style={{ flex: 1, textAlign: 'center' }}>
                      <div style={{
                        height: '48px', backgroundColor: step.color, borderRadius: '6px',
                        display: 'flex', alignItems: 'center', justifyContent: 'center',
                        width: `${width}%`, minWidth: step.value === null ? '110px' : '60px', margin: '0 auto',
                        color: i === 2 ? WHITE : TEXT, fontFamily: FONT, fontSize: step.value === null ? '13px' : '18px', fontWeight: 700,
                      }}>{countText(step.value)}</div>
                      <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '4px' }}>{step.label}</div>
                    </div>
                  )
                })}
              </div>
              {dashboard.total_accepted !== 0 && (
                <div style={{ display: 'flex', gap: '24px', marginTop: '12px', fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, justifyContent: 'center', flexWrap: 'wrap' }}>
                  <span>Accept rate: <b style={{ color: (dashboard.accept_rate ?? 0) >= 8 ? BRAND : TEXT }}>{rateText(dashboard.accept_rate)}</b></span>
                  <span>Purchase rate: <b style={{ color: (dashboard.purchase_rate ?? 0) >= 30 ? BRAND : TEXT }}>{rateText(dashboard.purchase_rate)}</b></span>
                  <span>Pending claims: {countText(dashboard.pending_claims)}</span>
                </div>
              )}
            </div>

            {/* Key Metrics */}
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(160px, 1fr))', gap: '12px', marginTop: '16px' }}>
              <MetricCard label="Active Deals" value={String(dashboard.active_deals)} />
              <MetricCard label="Total Spent" value={formatCents(dashboard.total_spent_cents)} />
              <MetricCard label="Balance" value={formatCents(dashboard.balance_cents)} />
              <MetricCard label="Accept Rate" value={rateText(dashboard.accept_rate)} highlight={(dashboard.accept_rate ?? 0) >= 8} />
            </div>

            {/* Daily chart */}
            {dashboard.daily.length > 0 && (() => {
              const sorted = [...dashboard.daily].sort((a, b) => a.date.localeCompare(b.date))
              // Show date labels every N bars to avoid overcrowding
              const labelEvery = sorted.length <= 14 ? 2 : sorted.length <= 30 ? 5 : 10
              return (
              <div style={{ ...cardStyle, marginTop: '16px' }}>
                <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Swaps, last {dashDays} days</div>
                <SwapBars days={sorted} footer={
                  <div style={{ display: 'flex', gap: '3px', marginTop: '4px' }}>
                    {sorted.map((d, i) => (
                      <div key={d.date} style={{ flex: 1, textAlign: 'center', fontFamily: FONT, fontSize: '9px', color: TEXT_SEC }}>
                        {i % labelEvery === 0 ? new Date(d.date + 'T12:00:00').toLocaleDateString(undefined, { month: 'short', day: 'numeric' }) : ''}
                      </div>
                    ))}
                  </div>
                } />
              </div>
              )
            })()}

            {/* Quick actions */}
            <div style={{ display: 'flex', gap: '12px', marginTop: '16px' }}>
              <button onClick={() => setScreen('create-deal')} style={primaryBtn}>Create New Deal</button>
              <button onClick={() => setScreen('deposit')} style={secondaryBtn}>Add Funds</button>
            </div>
          </>
        )}

        {/* ================================================================ */}
        {/* DEALS LIST */}
        {/* ================================================================ */}
        {screen === 'deals' && (() => {
          const filtered = dealFilter === 'all' ? deals : deals.filter(d => d.status === dealFilter)
          return (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: '8px' }}>
              <h1 style={h1Style}>Your Deals</h1>
              <button onClick={() => setScreen('create-deal')} style={primaryBtn}>New Deal</button>
            </div>
            {deals.length > 0 && (
              <div style={{ display: 'flex', gap: '6px', marginTop: '12px' }}>
                {(['all', 'active', 'pending_review', 'paused'] as const).map(f => (
                  <button key={f} onClick={() => setDealFilter(f)} style={{
                    padding: '4px 12px', borderRadius: '6px', fontFamily: FONT, fontSize: '13px', fontWeight: 600,
                    cursor: 'pointer', border: `1px solid ${dealFilter === f ? BRAND : BORDER}`,
                    backgroundColor: dealFilter === f ? BRAND_LIGHT : 'transparent', color: dealFilter === f ? BRAND : TEXT_SEC,
                    textTransform: 'capitalize',
                  }}>{f === 'pending_review' ? 'In Review' : f} {f === 'all' ? `(${deals.length})` : `(${deals.filter(d => d.status === f).length})`}</button>
                ))}
              </div>
            )}
            {deals.length === 0 && (
              <div style={{ ...cardStyle, marginTop: '16px', textAlign: 'center', padding: '48px 24px' }}>
                <div style={{ fontFamily: FONT, fontSize: '16px', color: TEXT_SEC }}>You haven't created any deals yet. Create your first to reach Groflo shoppers.</div>
                <button onClick={() => setScreen('create-deal')} style={{ ...primaryBtn, marginTop: '16px' }}>Create First Deal</button>
              </div>
            )}
            {filtered.map(deal => (
              <div key={deal.id} style={{ ...cardStyle, marginTop: '12px', cursor: 'pointer', transition: 'box-shadow 0.15s' }} onClick={() => openDealDetail(deal.id)}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
                  <div style={{ display: 'flex', gap: '12px', alignItems: 'flex-start' }}>
                    <BrandLogo brand={deal.offer_brand} size={40} />
                    <div>
                    <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT }}>{deal.offer_brand} {deal.offer_product}</div>
                    <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '2px' }}>replaces: {deal.competitor_product}</div>
                    <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC }}>Discount: {formatCents(deal.discount_cents)} | Budget: {formatCents(deal.daily_budget_cents)}</div>
                    {deal.daily_budget_cents > 0 && (
                      <div style={{ display: 'flex', alignItems: 'center', gap: '6px', marginTop: '4px' }}>
                        <div style={{ flex: 1, height: '4px', backgroundColor: BORDER, borderRadius: '2px', overflow: 'hidden', maxWidth: '120px' }}>
                          <div style={{ height: '100%', borderRadius: '2px', width: `${Math.min((budgetUsed(deal) / deal.daily_budget_cents) * 100, 100)}%`,
                            backgroundColor: (budgetUsed(deal) / deal.daily_budget_cents) > 0.9 ? '#E57373' : (budgetUsed(deal) / deal.daily_budget_cents) > 0.7 ? '#FFB74D' : BRAND,
                          }} />
                        </div>
                        <span style={{ fontFamily: FONT, fontSize: '11px', color: TEXT_SEC }}>{Math.round((budgetUsed(deal) / deal.daily_budget_cents) * 100)}% used</span>
                      </div>
                    )}
                  </div>
                  </div>
                  <div style={{ display: 'flex', gap: '8px', alignItems: 'center' }}>
                    <span style={{ fontFamily: FONT, fontSize: '12px', fontWeight: 600, padding: '4px 8px', borderRadius: '4px', backgroundColor: deal.status === 'active' ? BRAND_LIGHT : deal.status === 'pending_review' ? '#E3F2FD' : deal.status === 'rejected' ? '#FFEBEE' : '#FFF3E0', color: deal.status === 'active' ? BRAND : deal.status === 'pending_review' ? '#1565C0' : deal.status === 'rejected' ? '#C62828' : '#E65100' }}>{deal.status === 'pending_review' ? 'In Review' : deal.status}</span>
                    {deal.deal_type !== 'sku_swap' && (
                      <span style={{ fontFamily: FONT, fontSize: '11px', fontWeight: 600, padding: '2px 6px', borderRadius: '4px', backgroundColor: '#E3F2FD', color: '#1565C0' }}>{deal.deal_type}</span>
                    )}
                  </div>
                </div>
                <div style={{ display: 'flex', gap: '24px', marginTop: '12px', fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, flexWrap: 'wrap' }}>
                  <span>Offered: {countText(deal.offered)}</span>
                  <span>Accepted: {countText(deal.accepted)}</span>
                  <span>Declined: {countText(deal.declined)}</span>
                  <span style={{ color: (deal.accept_rate ?? 0) >= 8 ? BRAND : TEXT_SEC, fontWeight: (deal.accept_rate ?? 0) >= 8 ? 600 : 400 }}>Rate: {rateText(deal.accept_rate)}</span>
                </div>
                {deal.status === 'pending_review' && (
                  <div style={{ fontFamily: FONT, fontSize: '12px', color: '#1565C0', marginTop: '8px', padding: '6px 10px', backgroundColor: '#E3F2FD', borderRadius: '6px' }}>
                    Submitted for review — your deal will go live once approved by our team.
                  </div>
                )}
                {deal.status === 'rejected' && deal.review_note && (
                  <div style={{ fontFamily: FONT, fontSize: '12px', color: '#C62828', marginTop: '8px', padding: '6px 10px', backgroundColor: '#FFEBEE', borderRadius: '6px' }}>
                    Review note: {deal.review_note}
                  </div>
                )}
                <div style={{ display: 'flex', gap: '8px', marginTop: '12px' }} onClick={e => e.stopPropagation()}>
                  {deal.status === 'active' && (
                    <button onClick={() => dealAction(() => api(`/brand/deals/${deal.id}`, { method: 'PUT', body: JSON.stringify({ status: 'paused' }) }))} style={smallBtn}>Pause</button>
                  )}
                  {deal.status === 'paused' && (
                    <button onClick={() => dealAction(() => api(`/brand/deals/${deal.id}`, { method: 'PUT', body: JSON.stringify({ status: 'active' }) }))} style={{ ...smallBtn, color: BRAND }}>Resume</button>
                  )}
                  <button onClick={() => { if (confirm('Delete this deal?')) dealAction(() => api(`/brand/deals/${deal.id}`, { method: 'DELETE' })) }} style={{ ...smallBtn, color: ERROR }}>Delete</button>
                  <button onClick={() => openDealDetail(deal.id)} style={{ ...smallBtn, color: BRAND }}>Details</button>
                </div>
              </div>
            ))}
          </>
          )
        })()}

        {/* ================================================================ */}
        {/* DEAL DETAIL */}
        {/* ================================================================ */}
        {screen === 'deal-detail' && (() => {
          const deal = deals.find(d => d.id === selectedDealId)
          if (!deal) {
            return (
              <div style={{ fontFamily: FONT, color: TEXT_SEC, textAlign: 'center', padding: '48px' }}>
                {dealsLoaded ? <>Deal not found. <button onClick={() => setScreen('deals')} style={linkBtn}>Back to deals</button></> : 'Loading...'}
              </div>
            )
          }
          return (
            <>
              <DealCampaign
                key={deal.id}
                deal={deal}
                brand={String(user?.brand_user_id ?? '')}
                statement={statement?.deal_id === deal.id ? statement : null}
                funding={funding}
                deposit={deposit?.dealId === deal.id ? deposit : null}
                pausing={pausing}
                onBack={() => setScreen('deals')}
                onTogglePause={() => togglePause(deal)}
                onCredited={async (amountCents, key) => {
                  // Test mode: the server credited it in its reply. Show it once
                  // the page has reloaded from the server.
                  await refreshDeal(deal.id)
                  setDeposit({ dealId: deal.id, key, status: 'received', amountCents })
                  api<BrandUser>('/brand/me').then(setUser).catch(err => setLoadError(errorText(err)))
                }}
              />

              {/* Budget and discount */}
              <h2 style={{ ...h2Style, marginTop: '32px' }}>Budget and discount</h2>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(160px, 1fr))', gap: '12px', marginTop: '12px' }}>
                {/* Editable budget */}
                <div style={{ ...cardStyle, padding: '16px' }}>
                  <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC }}>Budget</div>
                  {editingBudget ? (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '4px', marginTop: '4px' }}>
                      <span style={{ fontFamily: FONT, fontSize: '18px', fontWeight: 700, color: TEXT }}>$</span>
                      <input type="number" value={editBudgetVal} onChange={e => setEditBudgetVal(e.target.value)} autoFocus
                        onKeyDown={e => { if (e.key === 'Enter') saveDollarField(deal.id, 'daily_budget_cents', editBudgetVal); if (e.key === 'Escape') { setEditingBudget(false); setEditError(null) } }}
                        style={{ ...inputStyle, padding: '4px 6px', fontSize: '18px', fontWeight: 700, width: '90px' }} />
                      <button onClick={() => saveDollarField(deal.id, 'daily_budget_cents', editBudgetVal)} disabled={editSaving} style={{ ...smallBtn, color: BRAND }}>Save</button>
                      <button onClick={() => { setEditingBudget(false); setEditError(null) }} style={{ ...smallBtn, color: TEXT_SEC }}>Cancel</button>
                    </div>
                  ) : (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '6px', marginTop: '4px', cursor: 'pointer' }} onClick={() => { setEditBudgetVal((deal.daily_budget_cents / 100).toFixed(2)); setEditingBudget(true) }}>
                      <span style={{ fontFamily: FONT, fontSize: '24px', fontWeight: 700, color: TEXT }}>{formatCents(deal.daily_budget_cents)}</span>
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke={TEXT_SEC} strokeWidth="2" strokeLinecap="round"><path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/></svg>
                    </div>
                  )}
                  {editError?.field === 'daily_budget_cents' && (
                    <div role="alert" style={{ fontFamily: FONT, fontSize: '13px', color: ERROR, marginTop: '6px' }}>{editError.msg}</div>
                  )}
                </div>
                {/* Editable discount */}
                <div style={{ ...cardStyle, padding: '16px' }}>
                  <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC }}>Discount</div>
                  {editingDiscount ? (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '4px', marginTop: '4px' }}>
                      <span style={{ fontFamily: FONT, fontSize: '18px', fontWeight: 700, color: TEXT }}>$</span>
                      <input type="number" value={editDiscountVal} onChange={e => setEditDiscountVal(e.target.value)} autoFocus
                        onKeyDown={e => { if (e.key === 'Enter') saveDollarField(deal.id, 'discount_cents', editDiscountVal); if (e.key === 'Escape') { setEditingDiscount(false); setEditError(null) } }}
                        style={{ ...inputStyle, padding: '4px 6px', fontSize: '18px', fontWeight: 700, width: '90px' }} />
                      <button onClick={() => saveDollarField(deal.id, 'discount_cents', editDiscountVal)} disabled={editSaving} style={{ ...smallBtn, color: BRAND }}>Save</button>
                      <button onClick={() => { setEditingDiscount(false); setEditError(null) }} style={{ ...smallBtn, color: TEXT_SEC }}>Cancel</button>
                    </div>
                  ) : (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '6px', marginTop: '4px', cursor: 'pointer' }} onClick={() => { setEditDiscountVal((deal.discount_cents / 100).toFixed(2)); setEditingDiscount(true) }}>
                      <span style={{ fontFamily: FONT, fontSize: '24px', fontWeight: 700, color: TEXT }}>{formatCents(deal.discount_cents)}</span>
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke={TEXT_SEC} strokeWidth="2" strokeLinecap="round"><path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/></svg>
                    </div>
                  )}
                  {editError?.field === 'discount_cents' && (
                    <div role="alert" style={{ fontFamily: FONT, fontSize: '13px', color: ERROR, marginTop: '6px' }}>{editError.msg}</div>
                  )}
                </div>
              </div>

              {/* Budget utilization bar */}
              {deal.daily_budget_cents > 0 && (
                <div style={{ ...cardStyle, marginTop: '12px', padding: '14px 16px' }}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', fontFamily: FONT, fontSize: '13px', marginBottom: '6px' }}>
                    <span style={{ color: TEXT_SEC }}>Budget utilization</span>
                    <span style={{ fontWeight: 600, color: TEXT }}>{Math.min(Math.round((budgetUsed(deal) / deal.daily_budget_cents) * 100), 100)}%</span>
                  </div>
                  <div style={{ height: '8px', backgroundColor: BORDER, borderRadius: '4px', overflow: 'hidden' }}>
                    <div style={{
                      height: '100%', borderRadius: '4px', transition: 'width 0.3s',
                      width: `${Math.min((budgetUsed(deal) / deal.daily_budget_cents) * 100, 100)}%`,
                      backgroundColor: (budgetUsed(deal) / deal.daily_budget_cents) > 0.9 ? '#E57373' : (budgetUsed(deal) / deal.daily_budget_cents) > 0.7 ? '#FFB74D' : BRAND,
                    }} />
                  </div>
                  <div style={{ fontFamily: FONT, fontSize: '12px', color: TEXT_SEC, marginTop: '4px' }}>
                    {formatCents(deal.daily_budget_cents - budgetUsed(deal))} remaining
                    {(budgetUsed(deal) / deal.daily_budget_cents) > 0.9 && <span style={{ color: '#E57373', fontWeight: 600 }}>. Budget nearly used up.</span>}
                  </div>
                </div>
              )}

              {dealDetailLoading ? (
                <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC, textAlign: 'center', padding: '32px' }}>Loading performance data...</div>
              ) : (
                <>
                  {/* Performance chart */}
                  {dealPerf.length > 0 && (
                    <div style={{ ...cardStyle, marginTop: '16px' }}>
                      <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Daily performance, last 30 days</div>
                      <SwapBars days={[...dealPerf].sort((a, b) => a.date.localeCompare(b.date))
                        .map(d => ({ date: d.date, offered: d.impressions, accepted: d.accepts }))} />
                    </div>
                  )}

                  {/* Decline reasons + Optimization in two columns */}
                  <div style={{ display: 'grid', gridTemplateColumns: dealDeclineReasons.length > 0 ? '1fr 1fr' : '1fr', gap: '16px', marginTop: '16px' }}>
                    {/* Decline reasons */}
                    {dealDeclineReasons.length > 0 && (
                      <div style={cardStyle}>
                        <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '12px' }}>Top Decline Reasons</div>
                        {dealDeclineReasons.map(dr => {
                          // A withheld count (under 5 shoppers) draws no bar, so
                          // its length never shows the number.
                          const maxCount = Math.max(...dealDeclineReasons.map(x => x.count ?? 0), 1)
                          return (
                            <div key={dr.reason} style={{ display: 'flex', alignItems: 'center', gap: '8px', marginBottom: '8px' }}>
                              <div style={{ flex: 1 }}>
                                <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT, textTransform: 'capitalize' }}>{dr.reason.replace(/_/g, ' ')}</div>
                                <div style={{ height: '6px', backgroundColor: BORDER, borderRadius: '3px', marginTop: '4px', overflow: 'hidden' }}>
                                  {dr.count !== null && <div style={{ height: '100%', backgroundColor: '#E57373', borderRadius: '3px', width: `${(dr.count / maxCount) * 100}%` }} />}
                                </div>
                              </div>
                              <span style={{ fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: TEXT_SEC, minWidth: '32px', textAlign: 'right', whiteSpace: 'nowrap' }}>{countText(dr.count)}</span>
                            </div>
                          )
                        })}
                      </div>
                    )}

                    {/* Optimization recommendations */}
                    {dealRecs.length > 0 && (
                      <div style={cardStyle}>
                        <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '12px' }}>Optimization Recommendations</div>
                        {dealRecs.map((rec, i) => (
                          <div key={i} style={{ marginBottom: '12px', padding: '10px', backgroundColor: rec.priority === 'high' ? '#FFF3E0' : BG, borderRadius: '8px', border: `1px solid ${rec.priority === 'high' ? '#FFE0B2' : BORDER}` }}>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                              <span style={{ fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: rec.priority === 'high' ? '#E65100' : TEXT }}>{rec.title}</span>
                              {rec.priority === 'high' && <span style={{ fontFamily: FONT, fontSize: '10px', fontWeight: 700, padding: '1px 5px', borderRadius: '3px', backgroundColor: '#FF9800', color: WHITE }}>HIGH</span>}
                            </div>
                            <div style={{ fontFamily: FONT, fontSize: '12px', color: TEXT_SEC, marginTop: '4px', lineHeight: 1.4 }}>{rec.description}</div>
                            {rec.action && <div style={{ fontFamily: FONT, fontSize: '12px', color: BRAND, fontWeight: 600, marginTop: '6px' }}>{rec.action}</div>}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  {/* Deal info */}
                  <div style={{ ...cardStyle, marginTop: '16px' }}>
                    <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '12px' }}>Deal Details</div>
                    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '8px', fontFamily: FONT, fontSize: '13px' }}>
                      <div><span style={{ color: TEXT_SEC }}>Competitor:</span> <span style={{ color: TEXT }}>{deal.competitor_product}</span></div>
                      <div><span style={{ color: TEXT_SEC }}>Discount:</span> <span style={{ color: TEXT }}>{formatCents(deal.discount_cents)}</span></div>
                      <div><span style={{ color: TEXT_SEC }}>Type:</span> <span style={{ color: TEXT, textTransform: 'capitalize' }}>{deal.deal_type.replace(/_/g, ' ')}</span></div>
                      <div><span style={{ color: TEXT_SEC }}>Created:</span> <span style={{ color: TEXT }}>{new Date(deal.created_at).toLocaleDateString()}</span></div>
                    </div>
                  </div>

                  {/* Actions (status and Pause or Resume are at the top) */}
                  <div style={{ display: 'flex', gap: '8px', marginTop: '16px' }}>
                    <button onClick={() => window.open(`/brand/export?type=swaps&deal_id=${deal.id}`, '_blank')} style={secondaryBtn}>Export CSV</button>
                    <button onClick={() => { if (confirm('Delete this deal?')) dealAction(() => api(`/brand/deals/${deal.id}`, { method: 'DELETE' }), () => setScreen('deals')) }} style={{ ...secondaryBtn, color: ERROR, borderColor: ERROR }}>Delete</button>
                  </div>
                </>
              )}
            </>
          )
        })()}

        {/* ================================================================ */}
        {/* CREATE DEAL */}
        {/* ================================================================ */}
        {screen === 'create-deal' && <CreateDealForm onCreated={() => { setScreen('deals'); loadDashboard() }} onCancel={() => setScreen('deals')} />}

        {/* ================================================================ */}
        {/* COMPETITIVE INTEL */}
        {/* ================================================================ */}
        {screen === 'intel' && <IntelPanel onCreateDeal={() => setScreen('create-deal')} />}

        {/* ================================================================ */}
        {/* TRANSACTIONS / BILLING */}
        {/* ================================================================ */}
        {screen === 'transactions' && (() => {
          // Totals come from the server's ledger, never from the visible rows.
          return (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <h1 style={h1Style}>Billing</h1>
              <button onClick={() => setScreen('deposit')} style={primaryBtn}>Add Funds</button>
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(160px, 1fr))', gap: '12px', marginTop: '16px' }}>
              <MetricCard label="Current Balance" value={formatCents(user?.balance_cents || 0)} />
              <MetricCard label="Total Deposited" value={formatCents(funding?.collected_cents || 0)} />
              <MetricCard label="Total Spent" value={formatCents(funding?.spent_cents || 0)} />
              <MetricCard label="Held for Rebates" value={formatCents(funding?.held_cents || 0)} />
              <MetricCard label="Owed" value={formatCents(funding?.owed_cents || 0)} />
            </div>
            {transactions.length === 0 ? (
              <div style={{ ...cardStyle, marginTop: '16px', textAlign: 'center', padding: '48px 24px' }}>
                <div style={{ fontFamily: FONT, fontSize: '16px', color: TEXT_SEC }}>No transactions yet</div>
                <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '8px' }}>Add funds to start running deals.</div>
                <button onClick={() => setScreen('deposit')} style={{ ...primaryBtn, marginTop: '16px' }}>Add Funds</button>
              </div>
            ) : (
              <table style={{ width: '100%', marginTop: '16px', borderCollapse: 'collapse', fontFamily: FONT, fontSize: '14px' }}>
                <thead>
                  <tr style={{ borderBottom: `2px solid ${BORDER}` }}>
                    <th style={thStyle}>Date</th>
                    <th style={thStyle}>Type</th>
                    <th style={thStyle}>Amount</th>
                    <th style={thStyle}>Description</th>
                  </tr>
                </thead>
                <tbody>
                  {transactions.map(t => (
                    <tr key={t.id} style={{ borderBottom: `1px solid ${BORDER}` }}>
                      <td style={tdStyle}>{new Date(t.created_at).toLocaleDateString()}</td>
                      <td style={tdStyle}><span style={{ fontWeight: 600, color: isCredit(t.type) ? BRAND : TEXT }}>{t.type}</span></td>
                      <td style={tdStyle}>{isCredit(t.type) ? '+' : '-'}{formatCents(t.amount_cents)}</td>
                      <td style={tdStyle}>{t.description}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </>
          )
        })()}

        {/* ================================================================ */}
        {/* DEPOSIT */}
        {/* ================================================================ */}
        {screen === 'deposit' && <DepositForm user={user} onDeposited={() => { setScreen('transactions'); api<BrandUser>('/brand/me').then(setUser).catch(err => setLoadError(errorText(err))) }} onCancel={() => setScreen('transactions')} />}

        {/* ================================================================ */}
        {/* ACCOUNT */}
        {/* ================================================================ */}
        {screen === 'account' && user && (
          <>
            <h1 style={h1Style}>Account</h1>
            <div style={{ ...cardStyle, marginTop: '16px' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '16px', marginBottom: '16px' }}>
                <div style={{ position: 'relative', cursor: 'pointer' }} onClick={() => logoInputRef.current?.click()}>
                  <BrandLogo brand={user.company_name} brandUserId={user.has_logo ? user.brand_user_id : undefined} size={56} />
                  <div style={{
                    position: 'absolute', bottom: -2, right: -2,
                    width: 20, height: 20, borderRadius: '50%',
                    backgroundColor: BRAND, color: WHITE,
                    display: 'flex', alignItems: 'center', justifyContent: 'center',
                    fontSize: '12px', fontWeight: 700, border: `2px solid ${WHITE}`,
                  }}>✎</div>
                  <input
                    ref={logoInputRef}
                    type="file"
                    accept="image/png,image/jpeg,image/webp,image/gif"
                    style={{ display: 'none' }}
                    onChange={handleLogoUpload}
                  />
                </div>
                <div>
                  <div style={{ fontFamily: FONT, fontSize: '18px', fontWeight: 600, color: TEXT }}>{user.company_name}</div>
                  <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC }}>{user.email}</div>
                </div>
                {user.badge === 'founding' && <span style={{ fontFamily: FONT, fontSize: '11px', fontWeight: 700, color: WHITE, backgroundColor: '#FF9800', padding: '3px 8px', borderRadius: '4px', marginLeft: 'auto' }}>FOUNDING BRAND</span>}
              </div>
              <div style={{ borderTop: `1px solid ${BORDER}`, paddingTop: '16px', display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '12px', fontFamily: FONT, fontSize: '14px' }}>
                <div><span style={{ color: TEXT_SEC }}>Balance:</span> <span style={{ fontWeight: 600, color: TEXT }}>{formatCents(user.balance_cents)}</span></div>
                <div><span style={{ color: TEXT_SEC }}>Member since:</span> <span style={{ color: TEXT }}>{new Date(user.created_at).toLocaleDateString()}</span></div>
                <div><span style={{ color: TEXT_SEC }}>Account ID:</span> <span style={{ color: TEXT }}>#{user.brand_user_id}</span></div>
                <div><span style={{ color: TEXT_SEC }}>Status:</span> <span style={{ color: BRAND, fontWeight: 600 }}>{user.verified ? 'Verified' : 'Unverified'}</span></div>
              </div>
              {!user.verified && (
                <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '12px', display: 'flex', gap: '8px', alignItems: 'center', flexWrap: 'wrap' }}>
                  <span>
                    {user.verify_email_sent
                      ? `Open the confirm link we emailed to ${user.email}. Weekly recaps start once the address is confirmed.`
                      : 'We could not send the confirm email yet. Use Resend email or contact support.'}
                  </span>
                  <button onClick={resendVerify} disabled={resendMsg === 'Sending...'} style={{ ...smallBtn, color: BRAND }}>Resend email</button>
                  {resendMsg && <span role="status">{resendMsg}</span>}
                </div>
              )}
            </div>

            <div style={{ ...cardStyle, marginTop: '16px' }}>
              <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT, marginBottom: '12px' }}>Quick Links</div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
                <button onClick={() => setScreen('deposit')} style={{ ...secondaryBtn, textAlign: 'left', display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  Add Funds <span style={{ color: TEXT_SEC }}>→</span>
                </button>
                <button onClick={() => setScreen('deals')} style={{ ...secondaryBtn, textAlign: 'left', display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  Manage Deals <span style={{ color: TEXT_SEC }}>→</span>
                </button>
                <button onClick={() => setScreen('transactions')} style={{ ...secondaryBtn, textAlign: 'left', display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  Billing History <span style={{ color: TEXT_SEC }}>→</span>
                </button>
              </div>
            </div>

            <button onClick={handleLogout} style={{ ...secondaryBtn, color: ERROR, borderColor: ERROR, marginTop: '16px', width: '100%' }}>Sign Out</button>
          </>
        )}
      </div>

      {/* CRUFT FOR REMOVAL (2026-04-16) — local BrandFeedbackWidget disabled pending
          adoption of unified autovibe widget (rallytasks.com/shared/feedback-fab@1.js).
          See rallytasks board Need-column P0 task. */}
      {false && user?.can_submit_feedback && (
        <BrandFeedbackWidget />
      )}
    </div>
  )
}

// =============================================================================
// SUB-COMPONENTS
// =============================================================================

function NavLink({ active, onClick, children }: { active: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button onClick={onClick} style={{
      background: 'none', border: 'none', cursor: 'pointer',
      fontFamily: FONT, fontSize: '14px', fontWeight: active ? 600 : 400,
      color: active ? BRAND : TEXT_SEC,
      borderBottom: active ? `2px solid ${BRAND}` : '2px solid transparent',
      padding: '4px 0',
    }}>{children}</button>
  )
}

function MetricCard({ label, value, highlight }: { label: string; value: string; highlight?: boolean }) {
  return (
    <div style={{ ...cardStyle, padding: '16px' }}>
      <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC }}>{label}</div>
      <div style={{ fontFamily: FONT, fontSize: '24px', fontWeight: 700, color: highlight ? BRAND : TEXT, marginTop: '4px' }}>{value}</div>
    </div>
  )
}

// SwapBars draws swaps offered per day with the accepted ones inside. A count
// the server withheld (under 5 shoppers) draws as a dashed stub and its
// tooltip says "Fewer than 5", so no bar's height shows the number.
function SwapBars({ days, footer }: { days: { date: string; offered: number | null; accepted: number | null }[]; footer?: React.ReactNode }) {
  const maxVal = Math.max(...days.map(d => d.offered ?? 0), ...days.map(d => d.accepted ?? 0), 1)
  const stub: React.CSSProperties = { height: '6px', border: `1px dashed ${TEXT_TER}`, borderRadius: '2px', boxSizing: 'border-box' }
  const swatch = (s: React.CSSProperties) => <span style={{ display: 'inline-block', width: '8px', height: '8px', borderRadius: '2px', marginRight: '4px', ...s }} />
  return (
    <>
      <div style={{ display: 'flex', gap: '3px', alignItems: 'flex-end', height: '120px' }}>
        {days.map(d => (
          <div key={d.date} title={`${d.date}: ${countText(d.offered)} offered, ${countText(d.accepted)} accepted`} style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'stretch' }}>
            {d.offered === null ? <div style={stub} /> : (
              <div style={{ width: '100%', backgroundColor: BRAND_LIGHT, borderRadius: '2px', height: `${(d.offered / maxVal) * 100}px`, position: 'relative', minHeight: d.offered > 0 ? '4px' : '0px' }}>
                {d.accepted === null
                  ? <div style={{ ...stub, position: 'absolute', bottom: 0, width: '100%' }} />
                  : <div style={{ position: 'absolute', bottom: 0, width: '100%', backgroundColor: BRAND, borderRadius: '2px', height: `${(d.accepted / maxVal) * 100}px`, minHeight: d.accepted > 0 ? '4px' : '0px' }} />}
              </div>
            )}
          </div>
        ))}
      </div>
      {footer}
      <div style={{ display: 'flex', gap: '16px', marginTop: '8px', fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, flexWrap: 'wrap' }}>
        <span>{swatch({ backgroundColor: BRAND_LIGHT })}Offered</span>
        <span>{swatch({ backgroundColor: BRAND })}Accepted</span>
        {days.some(d => d.offered === null || d.accepted === null) && <span>{swatch({ border: `1px dashed ${TEXT_TER}` })}Fewer than 5 shoppers</span>}
      </div>
    </>
  )
}

function BrandLogo({ brand, brandUserId, size = 32 }: { brand: string; brandUserId?: number; size?: number }) {
  const [failed, setFailed] = useState(false)
  const fallback = (
    <div style={{
      width: size, height: size, borderRadius: '6px', backgroundColor: BRAND_LIGHT,
      display: 'flex', alignItems: 'center', justifyContent: 'center',
      fontFamily: FONT, fontSize: Math.round(size * 0.4), fontWeight: 700, color: BRAND,
      flexShrink: 0,
    }}>
      {brand ? brand.charAt(0).toUpperCase() : '?'}
    </div>
  )
  if (!brand || (failed && !brandUserId)) return fallback
  // Prefer brand portal logo if available, fall back to consumer logo endpoint
  const src = brandUserId ? `/brand/logo/${brandUserId}` : `/api/logo?brand=${encodeURIComponent(brand)}&v=4`
  if (failed) return fallback
  return (
    <img
      src={src}
      alt={brand}
      width={size}
      height={size}
      loading="lazy"
      style={{ borderRadius: '6px', objectFit: 'contain', border: `1px solid ${BORDER}`, flexShrink: 0, backgroundColor: WHITE }}
      onError={() => setFailed(true)}
    />
  )
}

function CreateDealForm({ onCreated, onCancel }: { onCreated: () => void; onCancel: () => void }) {
  const [form, setForm] = useState({
    competitor_product: '', offer_brand: '', offer_product: '',
    offer_size: '', competitor_size: '',
    offer_unit_price: '', competitor_unit_price: '',
    unit_label: '', why_bullets: '[]', allergen_notes: '',
    deal_type: 'sku_swap', quantity_offered: 1,
    trial_product_name: '', trial_size: '', campaign_tag: '', upc: '',
  })
  // Dollar fields are kept as typed and only tidied on blur, so typing is
  // never reformatted mid-keystroke. They become cents on submit.
  const [money, setMoney] = useState({ discount: '1.50', budget: '100.00', offer_price: '', competitor_price: '', max_rebate: '' })
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)

  const set = (key: string, val: string | number) => setForm(f => ({ ...f, [key]: val }))
  const setDollars = (key: keyof typeof money, val: string) => setMoney(m => ({ ...m, [key]: val }))
  const tidyField = (key: keyof typeof money) => setMoney(m => ({ ...m, [key]: tidyDollars(m[key]) }))
  const isFullyFree = form.deal_type === 'fully_free'

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError('')
    // Every amount is read exactly or the form refuses it; an empty optional
    // price means none. Nothing is guessed from a partial read.
    const fields: [keyof typeof money, string, boolean][] = [
      ['discount', 'Discount per swap', !isFullyFree],
      ['budget', 'Total Budget', true],
      ['offer_price', 'Your Price', false],
      ['competitor_price', 'Competitor Price', false],
      ['max_rebate', 'Most paid back per shopper', isFullyFree],
    ]
    const c: Partial<Record<keyof typeof money, number>> = {}
    for (const [key, label, required] of fields) {
      if (!required && money[key].trim() === '') { c[key] = 0; continue }
      const v = parseDollarsToCents(money[key])
      if (v === null) { setError(`${label}: ${DOLLARS_HINT}.`); return }
      c[key] = v
    }
    setSubmitting(true)
    const body = {
      ...form,
      // A free trial's shown amount is its rebate; the server fills it in.
      discount_cents: isFullyFree ? 0 : c.discount,
      daily_budget_cents: c.budget,
      offer_price_cents: c.offer_price,
      competitor_price_cents: c.competitor_price,
      max_rebate_cents: isFullyFree ? c.max_rebate : 0,
    }
    try {
      await api('/brand/deals', { method: 'POST', body: JSON.stringify(body) })
      onCreated()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create deal')
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
        <h1 style={h1Style}>Create New Deal</h1>
        <button onClick={onCancel} style={linkBtn}>Cancel</button>
      </div>
      {error && <div style={{ fontFamily: FONT, fontSize: '14px', color: ERROR, padding: '12px', backgroundColor: '#FFEBEE', borderRadius: '8px', marginTop: '12px' }}>{error}</div>}
      <form onSubmit={handleSubmit}>
        {/* Section: Product Details */}
        <div style={{ ...cardStyle, marginTop: '16px' }}>
          <div style={{ fontFamily: FONT, fontSize: '15px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Product Details</div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '16px' }}>
          <div>
            <label htmlFor="field-competitor-product" style={labelStyle}>Competitor Product</label>
            <input id="field-competitor-product" value={form.competitor_product} onChange={e => set('competitor_product', e.target.value)} required style={inputStyle} placeholder="e.g. Heinz Ketchup" />
          </div>
          <div>
            <label htmlFor="field-deal-type" style={labelStyle}>Deal Type</label>
            <select id="field-deal-type" value={form.deal_type} onChange={e => set('deal_type', e.target.value)} style={inputStyle}>
              <option value="sku_swap">SKU Swap</option>
              <option value="bogo">BOGO</option>
              <option value="fully_free">Free Trial</option>
              <option value="seasonal">Seasonal</option>
            </select>
          </div>
          <div>
            <label htmlFor="field-your-brand" style={labelStyle}>Your Brand</label>
            <input id="field-your-brand" value={form.offer_brand} onChange={e => set('offer_brand', e.target.value)} required style={inputStyle} placeholder="e.g. Sir Kensington's" />
          </div>
          <div>
            <label htmlFor="field-your-product" style={labelStyle}>Your Product</label>
            <input id="field-your-product" value={form.offer_product} onChange={e => set('offer_product', e.target.value)} required style={inputStyle} placeholder="e.g. Classic Ketchup" />
          </div>
          <div>
            <label htmlFor="field-your-size" style={labelStyle}>Your Size</label>
            <input id="field-your-size" value={form.offer_size} onChange={e => set('offer_size', e.target.value)} style={inputStyle} placeholder="e.g. 20 oz" />
          </div>
          <div>
            <label htmlFor="field-competitor-size" style={labelStyle}>Competitor Size</label>
            <input id="field-competitor-size" value={form.competitor_size} onChange={e => set('competitor_size', e.target.value)} style={inputStyle} />
          </div>
          </div>
        </div>

        {/* Section: Pricing & Budget */}
        <div style={{ ...cardStyle, marginTop: '16px' }}>
          <div style={{ fontFamily: FONT, fontSize: '15px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Pricing & Budget</div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '16px' }}>
          {!isFullyFree && (
            <div>
              <label htmlFor="field-discount-per-swap" style={labelStyle}>Discount per swap ($)</label>
              <input id="field-discount-per-swap" type="text" inputMode="decimal" value={money.discount} onChange={e => setDollars('discount', e.target.value)} onBlur={() => tidyField('discount')} style={inputStyle} />
            </div>
          )}
          <div>
            <label htmlFor="field-total-budget" style={labelStyle}>Total Budget ($)</label>
            <input id="field-total-budget" type="text" inputMode="decimal" value={money.budget} onChange={e => setDollars('budget', e.target.value)} onBlur={() => tidyField('budget')} style={inputStyle} />
          </div>
          <div>
            <label htmlFor="field-your-price" style={labelStyle}>Your Price ($)</label>
            <input id="field-your-price" type="text" inputMode="decimal" value={money.offer_price} onChange={e => setDollars('offer_price', e.target.value)} onBlur={() => tidyField('offer_price')} style={inputStyle} placeholder="0.00" />
          </div>
          <div>
            <label htmlFor="field-competitor-price" style={labelStyle}>Competitor Price ($)</label>
            <input id="field-competitor-price" type="text" inputMode="decimal" value={money.competitor_price} onChange={e => setDollars('competitor_price', e.target.value)} onBlur={() => tidyField('competitor_price')} style={inputStyle} placeholder="0.00" />
          </div>
          </div>
          <div style={{ fontFamily: FONT, fontSize: '12px', color: TEXT_SEC, marginTop: '8px', lineHeight: 1.4 }}>
            Pricing tier is auto-assigned based on product category. Discount is the amount the shopper saves by accepting your swap.
          </div>
        </div>

        {/* Section: Messaging */}
        <div style={{ ...cardStyle, marginTop: '16px' }}>
          <div style={{ fontFamily: FONT, fontSize: '15px', fontWeight: 600, color: TEXT, marginBottom: '16px' }}>Messaging</div>
          <div>
            <label htmlFor="field-why-switch" style={labelStyle}>Why should shoppers switch? (one reason per line)</label>
            <textarea id="field-why-switch" value={(() => { try { const arr = JSON.parse(form.why_bullets); return Array.isArray(arr) ? arr.join('\n') : '' } catch { return '' } })()}
              onChange={e => set('why_bullets', JSON.stringify(e.target.value.split('\n').filter(Boolean)))}
              style={{ ...inputStyle, height: '80px', resize: 'vertical' as const }} placeholder={'Better ingredients\nHigher customer ratings\nNo artificial preservatives'} />
          </div>
          <div style={{ marginTop: '16px' }}>
            <label htmlFor="field-allergen-notes" style={labelStyle}>Allergen notes</label>
            <input id="field-allergen-notes" value={form.allergen_notes} onChange={e => set('allergen_notes', e.target.value)} style={inputStyle} placeholder="e.g. Contains milk and soy. Made in a facility that processes tree nuts." />
          </div>
        </div>

        {/* Conditional fields */}
        {form.deal_type === 'bogo' && (
          <div style={{ marginTop: '16px' }}>
            <label htmlFor="field-quantity-offered" style={labelStyle}>Quantity Offered</label>
            <input id="field-quantity-offered" type="number" value={form.quantity_offered} onChange={e => set('quantity_offered', parseInt(e.target.value) || 2)} style={inputStyle} />
          </div>
        )}
        {isFullyFree && (
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '16px', marginTop: '16px' }}>
            <div>
              <label htmlFor="field-most-paid-back-per-shopper" style={labelStyle}>Most paid back per shopper ($)</label>
              <input id="field-most-paid-back-per-shopper" type="text" inputMode="decimal" value={money.max_rebate} onChange={e => setDollars('max_rebate', e.target.value)} onBlur={() => tidyField('max_rebate')} required style={inputStyle} placeholder="e.g. 3.49" />
            </div>
            <div>
              <label htmlFor="field-product-upc" style={labelStyle}>Product UPC</label>
              <input id="field-product-upc" value={form.upc} onChange={e => set('upc', e.target.value)} required style={inputStyle} placeholder="12-digit code on the package" />
            </div>
            <div style={{ gridColumn: '1 / -1', fontFamily: FONT, fontSize: '12px', color: TEXT_SEC, lineHeight: 1.4 }}>
              Shoppers pay at the store and get up to this amount back once their receipt shows the purchase.
            </div>
            <div>
              <label htmlFor="field-trial-product-name" style={labelStyle}>Trial Product Name</label>
              <input id="field-trial-product-name" value={form.trial_product_name} onChange={e => set('trial_product_name', e.target.value)} style={inputStyle} />
            </div>
            <div>
              <label htmlFor="field-trial-size" style={labelStyle}>Trial Size</label>
              <input id="field-trial-size" value={form.trial_size} onChange={e => set('trial_size', e.target.value)} style={inputStyle} />
            </div>
          </div>
        )}
        {form.deal_type === 'seasonal' && (
          <div style={{ marginTop: '16px' }}>
            <label htmlFor="field-campaign-tag" style={labelStyle}>Campaign Tag</label>
            <input id="field-campaign-tag" value={form.campaign_tag} onChange={e => set('campaign_tag', e.target.value)} style={inputStyle} placeholder="e.g. thanksgiving_2026" />
          </div>
        )}

        <button type="submit" disabled={submitting} style={{ ...primaryBtn, marginTop: '24px', width: '100%', padding: '12px', opacity: submitting ? 0.7 : 1 }}>
          {submitting ? 'Creating...' : 'Create Deal'}
        </button>
      </form>
    </div>
  )
}

function IntelPanel({ onCreateDeal }: { onCreateDeal: () => void }) {
  const [category, setCategory] = useState('')
  const [data, setData] = useState<{ category: string; total_swap_outs: number; total_offered?: number; suppressed?: boolean; swap_outs_suppressed?: boolean; top_brands: { brand: string; count: number }[]; details: { competitor_product: string; offer_brand: string; accepted: number; offered: number }[] } | null>(null)
  const [searching, setSearching] = useState(false)

  const search = async (cat?: string) => {
    const q = (cat || category).trim()
    if (!q) return
    if (cat) setCategory(cat)
    setSearching(true)
    try {
      const result = await api<typeof data>(`/brand/category-intel/${encodeURIComponent(q)}`)
      setData(result)
    } catch { setData(null) }
    finally { setSearching(false) }
  }

  const POPULAR = ['Ketchup', 'Cereal', 'Yogurt', 'Bread', 'Milk', 'Pasta sauce', 'Chips', 'Juice']

  return (
    <div>
      <h1 style={h1Style}>Competitive Swap Intel</h1>
      <p style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC, marginTop: '4px' }}>See which products are being swapped in any category. Anonymized, aggregated data — free for all brands.</p>
      <div style={{ display: 'flex', gap: '8px', marginTop: '16px' }}>
        <input value={category} onChange={e => setCategory(e.target.value)} onKeyDown={e => e.key === 'Enter' && search()} placeholder="Enter a product category..." style={{ ...inputStyle, flex: 1 }} />
        <button onClick={() => search()} disabled={searching} style={primaryBtn}>{searching ? '...' : 'Search'}</button>
      </div>
      <div style={{ display: 'flex', gap: '6px', flexWrap: 'wrap', marginTop: '10px' }}>
        {POPULAR.map(c => (
          <button key={c} onClick={() => search(c)} style={{
            padding: '4px 10px', borderRadius: '6px', fontFamily: FONT, fontSize: '12px',
            cursor: 'pointer', border: `1px solid ${BORDER}`, backgroundColor: 'transparent', color: TEXT_SEC,
          }}>{c}</button>
        ))}
      </div>
      {data && (
        <>
          <div style={{ ...cardStyle, marginTop: '16px' }}>
            <div style={{ fontFamily: FONT, fontSize: '18px', fontWeight: 600, color: TEXT }}>
              {data.suppressed
                ? `${data.category}: not enough shoppers yet to show totals`
                : data.swap_outs_suppressed
                  ? `${data.category}: ${data.total_offered ?? 0} swaps offered (too few shoppers accepted to show a count)`
                  : `${data.category}: ${data.total_swap_outs} swaps accepted of ${data.total_offered ?? 0} offered`}
            </div>
            {data.top_brands.length > 0 && (
              <div style={{ marginTop: '16px' }}>
                <div style={{ fontFamily: FONT, fontSize: '14px', fontWeight: 600, color: TEXT_SEC, marginBottom: '8px' }}>Top Replacement Brands</div>
                {data.top_brands.sort((a, b) => b.count - a.count).map((b, i) => {
                  const maxCount = Math.max(...data.top_brands.map(x => x.count), 1)
                  return (
                    <div key={b.brand} style={{ display: 'flex', alignItems: 'center', gap: '8px', padding: '8px 0', borderBottom: `1px solid ${BORDER}` }}>
                      <span style={{ fontFamily: FONT, fontSize: '12px', fontWeight: 600, color: TEXT_SEC, width: '20px', textAlign: 'right' }}>#{i + 1}</span>
                      <div style={{ flex: 1 }}>
                        <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT }}>{b.brand}</div>
                        <div style={{ height: '4px', backgroundColor: BORDER, borderRadius: '2px', marginTop: '4px', overflow: 'hidden' }}>
                          <div style={{ height: '100%', backgroundColor: BRAND, borderRadius: '2px', width: `${(b.count / maxCount) * 100}%`, transition: 'width 0.3s' }} />
                        </div>
                      </div>
                      <span style={{ fontFamily: FONT, fontSize: '14px', fontWeight: 600, color: TEXT, minWidth: '60px', textAlign: 'right' }}>{b.count} swaps</span>
                    </div>
                  )
                })}
              </div>
            )}
          </div>

          {/* Swap details table */}
          {data.details && data.details.length > 0 && (
            <div style={{ ...cardStyle, marginTop: '16px' }}>
              <div style={{ fontFamily: FONT, fontSize: '14px', fontWeight: 600, color: TEXT_SEC, marginBottom: '12px' }}>Swap Details</div>
              <table style={{ width: '100%', borderCollapse: 'collapse', fontFamily: FONT, fontSize: '13px' }}>
                <thead>
                  <tr style={{ borderBottom: `2px solid ${BORDER}` }}>
                    <th style={{ ...thStyle, fontSize: '12px' }}>Competitor</th>
                    <th style={{ ...thStyle, fontSize: '12px' }}>Replacement</th>
                    <th style={{ ...thStyle, fontSize: '12px', textAlign: 'right' }}>Offered</th>
                    <th style={{ ...thStyle, fontSize: '12px', textAlign: 'right' }}>Accepted</th>
                    <th style={{ ...thStyle, fontSize: '12px', textAlign: 'right' }}>Rate</th>
                  </tr>
                </thead>
                <tbody>
                  {data.details.sort((a, b) => b.accepted - a.accepted).map((d, i) => {
                    const rate = d.offered > 0 ? Math.round((d.accepted / d.offered) * 100) : 0
                    return (
                      <tr key={i} style={{ borderBottom: `1px solid ${BORDER}` }}>
                        <td style={{ ...tdStyle, fontSize: '13px' }}>{d.competitor_product}</td>
                        <td style={{ ...tdStyle, fontSize: '13px', fontWeight: 600 }}>{d.offer_brand}</td>
                        <td style={{ ...tdStyle, fontSize: '13px', textAlign: 'right' }}>{d.offered}</td>
                        <td style={{ ...tdStyle, fontSize: '13px', textAlign: 'right' }}>{d.accepted}</td>
                        <td style={{ ...tdStyle, fontSize: '13px', textAlign: 'right', fontWeight: 600, color: rate >= 8 ? BRAND : TEXT_SEC }}>{rate}%</td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}

          {/* CTA */}
          <div style={{ ...cardStyle, marginTop: '16px', borderLeft: `4px solid ${BRAND}`, display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: '12px' }}>
            <div>
              <div style={{ fontFamily: FONT, fontSize: '15px', fontWeight: 600, color: TEXT }}>Want to compete in {data.category}?</div>
              <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '2px' }}>Create a deal targeting {data.category} shoppers and start getting swaps.</div>
            </div>
            <button onClick={onCreateDeal} style={primaryBtn}>Create Deal</button>
          </div>
        </>
      )}
    </div>
  )
}

// DealCampaign is a deal's page, money first: its status, the brand's funds
// with Add funds, how the deal is billed, its statement and results, and the
// swap card shoppers see. The server works out every amount and count.
function DealCampaign({ deal, brand, statement, funding, deposit: paid, pausing, onBack, onTogglePause, onCredited }: {
  deal: Deal
  brand: string // the signed-in brand, which owns the pending deposit attempt
  statement: Statement | null // null while it loads
  funding: Funding | null
  deposit: DepositState | null // a deposit just made for this deal
  pausing: boolean
  onBack: () => void
  onTogglePause: () => void
  onCredited: (amountCents: number, key: string) => Promise<void>
}) {
  const [checkout, setCheckout] = useState(false)
  const [amount, setAmount] = useState('100.00')
  const [amountFocus, setAmountFocus] = useState(false)
  const [whyOpen, setWhyOpen] = useState(true)
  const [allLines, setAllLines] = useState(false)
  const deposit = useDeposit(brand, async (amountCents, key) => {
    await onCredited(amountCents, key)
    setCheckout(false)
  })
  const amountCents = parseDollarsToCents(amount)
  const st = statement
  // The payment notice sits beside the deal's own notice, never over it.
  const notices = [
    paymentNotice(paid),
    campaignBanner({
      status: deal.status,
      reviewNote: deal.review_note,
      pausedForFunds: !!st?.paused_for_funds,
      outOfBudget: !!st?.out_of_budget,
      oneSwapCents: st ? st.swap_fee_cents + st.hold_cap_cents : 0,
    }),
  ].filter((b): b is Banner => b !== null)
  const results = st ? resultFigures(st) : null
  const preview = st ? swapPreview(deal, st.hold_cap_cents, st.receipt_by) : null
  const lines = st ? (allLines ? st.lines : st.lines.slice(0, 10)) : []

  const pay = (e: React.FormEvent) => {
    e.preventDefault()
    if (amountCents === null) {
      deposit.setError(`${DOLLARS_HINT}.`)
      return
    }
    deposit.submit(amountCents, deal.id)
  }
  // Cancel closes the form and drops an attempt in flight: its Checkout page
  // is never opened.
  const closeCheckout = () => {
    deposit.cancel()
    setCheckout(false)
  }

  return (
    <>
      <button onClick={onBack} style={{ ...linkBtn, minHeight: '44px' }}>&larr; Back</button>
      <div style={{ display: 'flex', alignItems: 'center', gap: '16px', flexWrap: 'wrap' }}>
        <BrandLogo brand={deal.offer_brand} size={48} />
        <div style={{ flex: 1, minWidth: '200px' }}>
          <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC }}>{deal.offer_brand}</div>
          <h1 style={h1Style}>{deal.offer_product}</h1>
        </div>
        {(deal.status === 'active' || deal.status === 'paused') && (
          <button onClick={onTogglePause} disabled={pausing} style={{ ...outlineBtn, opacity: pausing ? 0.6 : 1 }}>
            {deal.status === 'paused' ? (
              <><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" aria-hidden="true"><polygon points="6 4 20 12 6 20 6 4" /></svg>Resume</>
            ) : (
              <><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><line x1="9" y1="5" x2="9" y2="19" /><line x1="15" y1="5" x2="15" y2="19" /></svg>Pause new swaps</>
            )}
          </button>
        )}
      </div>

      {notices.map(banner => (
        <div key={banner.title + banner.tone} role="status" style={{ display: 'flex', alignItems: 'flex-start', gap: '12px', marginTop: '20px', padding: '14px 18px', borderRadius: '12px', backgroundColor: NOTICE[banner.tone].bg, border: `1px solid ${NOTICE[banner.tone].border}`, fontFamily: FONT, fontSize: '15px' }}>
          <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke={NOTICE[banner.tone].fg} strokeWidth="2" strokeLinecap="round" aria-hidden="true" style={{ flexShrink: 0, marginTop: '1px' }}><circle cx="12" cy="12" r="10" /><line x1="12" y1="8" x2="12" y2="12" /><line x1="12" y1="16" x2="12.01" y2="16" /></svg>
          <div>
            <div style={{ fontWeight: 600, color: NOTICE[banner.tone].fg }}>{banner.title}</div>
            <div style={{ color: TEXT, marginTop: '2px', lineHeight: 1.45 }}>{banner.body}</div>
          </div>
        </div>
      ))}

      {/* The brand's funds: one pool for all its deals (GET /brand/funding). */}
      <div style={{ ...cardStyle, padding: '24px', marginTop: '20px' }}>
        <div style={{ display: 'flex', alignItems: 'flex-start', gap: '24px', flexWrap: 'wrap' }}>
          <div style={{ flex: 1, minWidth: 0 }}>
            <h2 style={h2Style}>Your funds</h2>
            <p style={{ ...captionStyle, margin: '2px 0 16px' }}>All your deals share these funds.</p>
            {funding ? (
              <div style={{ display: 'flex', alignItems: 'flex-start', gap: '20px', flexWrap: 'wrap' }}>
                <Figure label="Added" value={formatCents(funding.collected_cents)} />
                <Operator sign="=" />
                <Figure label="Held for shoppers" value={formatCents(funding.held_cents)} caption="Until each receipt deadline" />
                <Operator sign="+" />
                <Figure label="Spent" value={formatCents(funding.spent_cents)} caption={`${formatCents(funding.fees_cents)} fees + ${formatCents(funding.rebates_paid_cents)} rebates`} />
                <Operator sign="+" />
                <Figure label="Left to spend" value={formatCents(funding.available_cents)}
                  color={(st && !st.funded) || funding.available_cents < 0 ? NOTICE.warning.fg : BRAND} />
                {funding.owed_cents > 0 && (
                  <Figure label="Owed" value={formatCents(funding.owed_cents)} caption="Add funds to pay it" color={NOTICE.warning.fg} />
                )}
              </div>
            ) : <p style={captionStyle}>Loading...</p>}
          </div>
          {!checkout && (
            <button onClick={() => setCheckout(true)} style={deal.status === 'pending_review' ? outlineBtn : primaryBtn44}>
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><line x1="12" y1="5" x2="12" y2="19" /><line x1="5" y1="12" x2="19" y2="12" /></svg>
              Add funds
            </button>
          )}
        </div>
        {checkout && (
          <form onSubmit={pay} style={{ borderTop: `1px solid ${BORDER}`, marginTop: '20px', paddingTop: '16px' }}>
            <h2 style={{ ...h2Style, marginBottom: '12px' }}>Add funds</h2>
            <div style={{ display: 'flex', alignItems: 'flex-end', gap: '12px', flexWrap: 'wrap' }}>
              <div>
                <label htmlFor="add-funds-amount" style={labelStyle}>Amount</label>
                <span style={{ display: 'flex', alignItems: 'center', gap: '6px', minHeight: '44px', width: '180px', padding: '0 14px', borderRadius: '12px', backgroundColor: WHITE, border: `1.5px solid ${deposit.error ? ERROR : amountFocus ? BRAND : BORDER}` }}>
                  <span aria-hidden="true" style={{ fontFamily: FONT, fontSize: '16px', color: TEXT_SEC }}>$</span>
                  <input id="add-funds-amount" inputMode="decimal" autoComplete="off" value={amount}
                    aria-describedby="add-funds-help" aria-invalid={amountCents === null}
                    onChange={e => { setAmount(e.target.value); deposit.setError('') }}
                    onFocus={() => setAmountFocus(true)}
                    onBlur={() => { setAmountFocus(false); setAmount(tidyDollars(amount)) }}
                    style={{ flex: 1, minWidth: 0, border: 0, outline: 0, background: 'transparent', fontFamily: FONT, fontSize: '16px', color: TEXT, fontVariantNumeric: 'tabular-nums' }} />
                </span>
              </div>
              <button type="submit" disabled={deposit.submitting} style={{ ...primaryBtn44, opacity: deposit.submitting ? 0.7 : 1 }}>
                {deposit.submitting ? 'Opening checkout...' : amountCents !== null ? `Pay ${formatCents(amountCents)}` : 'Pay'}
              </button>
              <button type="button" onClick={closeCheckout} style={outlineBtn}>Cancel</button>
            </div>
            <p id="add-funds-help" role={deposit.error ? 'alert' : undefined} style={{ ...captionStyle, margin: '8px 0 0', color: deposit.error ? ERROR : TEXT_SEC }}>
              {deposit.error || 'Minimum $50.00. All your deals share your funds. You pay by card on the next page.'}
            </p>
          </form>
        )}
      </div>

      {st && (
        <div style={{ display: 'flex', alignItems: 'flex-start', gap: '10px', padding: '0 4px', marginTop: '16px' }}>
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke={TEXT_SEC} strokeWidth="2" aria-hidden="true" style={{ flexShrink: 0, marginTop: '2px' }}><rect x="2" y="5" width="20" height="14" rx="2" /><line x1="2" y1="10" x2="22" y2="10" /></svg>
          <p style={{ fontFamily: FONT, fontSize: '15px', color: TEXT, lineHeight: 1.5, margin: 0 }}>{billingLine(st.swap_fee_cents, st.hold_cap_cents)}</p>
        </div>
      )}

      <div style={{ display: 'flex', alignItems: 'flex-start', gap: '20px', flexWrap: 'wrap', marginTop: '20px' }}>
        {/* Statement: this deal's money events, newest first. */}
        <div style={{ ...cardStyle, padding: 0, overflow: 'hidden', flex: '1.55 1 420px', minWidth: 0 }}>
          <h2 style={{ ...h2Style, padding: '18px 20px 10px' }}>Statement</h2>
          {!st ? (
            <p style={{ ...captionStyle, margin: 0, padding: '0 20px 20px' }}>Loading...</p>
          ) : st.lines.length === 0 ? (
            <p style={{ fontFamily: FONT, fontSize: '15px', color: TEXT_SEC, margin: 0, padding: '16px 20px 24px' }}>No activity yet. Swaps and payments for this deal show here.</p>
          ) : (
            <>
              <div style={{ overflowX: 'auto' }}>
                <table style={{ width: '100%', minWidth: '440px', borderCollapse: 'collapse', fontFamily: FONT, fontSize: '14px', fontVariantNumeric: 'tabular-nums' }}>
                  <thead>
                    <tr style={{ borderBottom: `2px solid ${BORDER}` }}>
                      <th scope="col" style={statementTh}>Date</th>
                      <th scope="col" style={statementTh}>Event</th>
                      <th scope="col" style={{ ...statementTh, textAlign: 'right' }}>Change</th>
                    </tr>
                  </thead>
                  <tbody>
                    {lines.map((l, i) => {
                      const row = statementRow(l)
                      return (
                        <tr key={i} style={{ borderBottom: `1px solid ${BORDER}` }}>
                          <td style={{ ...statementTd, color: TEXT_SEC, whiteSpace: 'nowrap' }}>{formatWhen(l.created_at)}</td>
                          <td style={statementTd}>
                            <div style={{ fontWeight: 600, color: TEXT }}>{row.event}</div>
                            {row.note && <div style={{ fontSize: '13px', color: TEXT_SEC, marginTop: '1px' }}>{row.note}</div>}
                          </td>
                          <td style={{ ...statementTd, textAlign: 'right', whiteSpace: 'nowrap', fontWeight: 600, color: row.tone === 'credit' ? SUCCESS : row.tone === 'debit' ? TEXT : TEXT_TER }}>{row.change}</td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
              {st.lines.length > lines.length && (
                <button onClick={() => setAllLines(true)} style={{ ...linkBtn, minHeight: '44px', padding: '0 20px' }}>Show all</button>
              )}
              <p style={{ ...captionStyle, margin: 0, padding: '12px 20px 16px', lineHeight: 1.5 }}>
                This deal has spent {formatCents(st.spent_cents)} and holds {formatCents(st.held_cents)} for shoppers. Change is what each event did to your funds, newest first.
              </p>
            </>
          )}
        </div>

        <div style={{ flex: '1 1 280px', minWidth: 0, display: 'flex', flexDirection: 'column', gap: '20px' }}>
          <div style={{ ...cardStyle, padding: '18px 20px' }}>
            <h2 style={{ ...h2Style, marginBottom: '14px' }}>Results</h2>
            {!results ? (
              <p style={{ ...captionStyle, margin: 0 }}>Loading...</p>
            ) : 'waiting' in results ? (
              <p style={{ fontFamily: FONT, fontSize: '15px', color: TEXT_SEC, margin: 0 }}>{results.waiting}</p>
            ) : (
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: '12px' }}>
                {([
                  [results.accepted, '', 'Accepted'],
                  [results.proven, results.provenShare, 'Proven by receipt'],
                  [results.paid, '', 'Rebates paid'],
                  [results.costPerProven, '', 'Cost per proven purchase'],
                ] as const).map(([value, share, label]) => (
                  <div key={label} style={{ display: 'flex', flexDirection: 'column', gap: '2px', fontFamily: FONT }}>
                    <b style={{ fontSize: '22px', fontWeight: 600, color: TEXT, fontVariantNumeric: 'tabular-nums' }}>
                      {value}{share && <span style={{ fontSize: '14px', fontWeight: 400, color: TEXT_SEC }}> {share}</span>}
                    </b>
                    <span style={{ fontSize: '13px', color: TEXT_SEC }}>{label}</span>
                  </div>
                ))}
              </div>
            )}
            <p style={{ ...captionStyle, margin: '12px 0 0', lineHeight: 1.5 }}>Counts under 5 shoppers are hidden in results. Statement lines never identify shoppers.</p>
          </div>

          {preview && (
            <div>
              <div style={eyebrowStyle}>What shoppers see</div>
              <div style={{ marginTop: '8px', padding: '12px 14px 14px', border: `1px solid ${BORDER}`, borderRadius: '10px', backgroundColor: WHITE, boxShadow: '0 1px 3px rgba(0,0,0,0.08)', fontFamily: FONT }}>
                <div style={{ fontSize: '13px', fontWeight: 600, color: TEXT_SEC }}>{preview.sponsor}</div>
                <div style={{ display: 'flex', alignItems: 'flex-start', gap: '10px', marginTop: '6px' }}>
                  <BrandLogo brand={deal.offer_brand} size={44} />
                  <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: '4px' }}>
                    <span style={{ fontSize: '15px', fontWeight: 600, color: TEXT }}>{preview.name}</span>
                    <span style={{ fontSize: '14px', color: TEXT_SEC }}>{preview.instead}</span>
                    {preview.price && <span style={{ fontSize: '14px', color: TEXT, lineHeight: 1.45 }}>{preview.price}</span>}
                    <button onClick={() => setWhyOpen(o => !o)} aria-expanded={whyOpen} style={{ ...linkBtn, alignSelf: 'flex-start', minHeight: '44px' }}>Why this?</button>
                  </div>
                </div>
                {whyOpen && (
                  <p style={{ fontSize: '14px', color: TEXT, lineHeight: 1.5, margin: '0', padding: '10px 12px', borderRadius: '8px', backgroundColor: BG }}>{preview.why}</p>
                )}
                <div aria-hidden="true" style={{ display: 'flex', gap: '8px', marginTop: '10px' }}>
                  <span style={{ flex: 1, minHeight: '44px', display: 'flex', alignItems: 'center', justifyContent: 'center', borderRadius: '10px', backgroundColor: BRAND, color: WHITE, fontSize: '15px', fontWeight: 600 }}>Swap</span>
                  <span style={{ width: '44px', minHeight: '44px', display: 'flex', alignItems: 'center', justifyContent: 'center', borderRadius: '10px', border: `1px solid ${BORDER}`, color: TEXT_SEC }}>
                    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round"><line x1="18" y1="6" x2="6" y2="18" /><line x1="6" y1="6" x2="18" y2="18" /></svg>
                  </span>
                </div>
              </div>
              <p style={{ ...captionStyle, margin: '8px 0 0' }}>Preview only. Shoppers who turn off Show sponsored deals never see it.</p>
            </div>
          )}
        </div>
      </div>
    </>
  )
}

// Figure is one directly labeled amount in the funds strip.
function Figure({ label, value, caption, color }: { label: string; value: string; caption?: string; color?: string }) {
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '4px', minWidth: '120px', fontFamily: FONT }}>
      <span style={{ fontSize: '13px', color: TEXT_SEC }}>{label}</span>
      <b style={{ fontSize: '24px', fontWeight: 600, lineHeight: 1.15, color: color || TEXT, fontVariantNumeric: 'tabular-nums' }}>{value}</b>
      {caption && <span style={{ fontSize: '13px', color: TEXT_SEC, maxWidth: '180px' }}>{caption}</span>}
    </div>
  )
}

// Operator sits between strip figures: Added = Held + Spent + Left to spend.
function Operator({ sign }: { sign: '=' | '+' }) {
  return <span aria-hidden="true" style={{ fontFamily: FONT, fontSize: '20px', color: TEXT_TER, paddingTop: '20px' }}>{sign}</span>
}

// useDeposit sends a deposit through the server: it opens Stripe Checkout,
// or in test mode the server credits it in its reply (onCredited, awaited
// before the form is free again). The attempt and its Idempotency-Key live
// in sessionStorage (depositAttempt.ts), so paying the same amount for the
// same deal again, even after leaving the page or a remount, reuses the key
// and the server returns the same Checkout session. One request at a time;
// Cancel drops a request in flight so its Checkout page never opens; the
// form stays busy while the browser leaves for Checkout. The server enforces
// the $50 minimum.
function useDeposit(brand: string, onCredited: (amountCents: number, key: string) => Promise<void> | void) {
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState('')
  const busy = useRef(false)
  const generation = useRef(0)

  const submit = async (amountCents: number, dealId = 0) => {
    if (busy.current) return
    busy.current = true
    const gen = ++generation.current
    const a = attemptFor(sessionStore(), brand, amountCents, dealId, () => crypto.randomUUID())
    setError('')
    setSubmitting(true)
    let leaving = false
    try {
      const data = await api<{ checkout_url?: string }>('/brand/deposit', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Idempotency-Key': a.key },
        body: JSON.stringify({ amount_cents: amountCents, deal_id: dealId || undefined }),
      })
      if (data.checkout_url) {
        if (gen !== generation.current) return // canceled while it was on its way
        leaving = true
        window.location.href = data.checkout_url
        return
      }
      clearAttempt(sessionStore(), a.key) // credited now: the next deposit is new
      await onCredited(amountCents, a.key)
    } catch (err) {
      if (gen === generation.current) setError(errorText(err))
    } finally {
      busy.current = false
      if (!leaving) setSubmitting(false)
    }
  }
  const cancel = () => {
    generation.current++
    setError('')
  }
  return { submit, submitting, error, setError, cancel }
}

function DepositForm({ user, onDeposited, onCancel }: { user: BrandUser | null; onDeposited: () => void; onCancel: () => void }) {
  const [amount, setAmount] = useState(100)
  const { submit, submitting, error } = useDeposit(String(user?.brand_user_id ?? ''), onDeposited)

  const handleDeposit = (e: React.FormEvent) => {
    e.preventDefault()
    submit(amount * 100)
  }

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
        <h1 style={h1Style}>Add Funds</h1>
        <button onClick={onCancel} style={linkBtn}>Cancel</button>
      </div>
      <div style={{ ...cardStyle, marginTop: '16px' }}>
        <div style={{ fontFamily: FONT, fontSize: '14px', color: TEXT_SEC }}>Current Balance</div>
        <div style={{ fontFamily: FONT, fontSize: '28px', fontWeight: 700, color: TEXT }}>{formatCents(user?.balance_cents || 0)}</div>
      </div>
      {error && <div style={{ fontFamily: FONT, fontSize: '14px', color: ERROR, padding: '12px', backgroundColor: '#FFEBEE', borderRadius: '8px', marginTop: '12px' }}>{error}</div>}
      <form onSubmit={handleDeposit} style={{ ...cardStyle, marginTop: '16px' }}>
        <label htmlFor="field-deposit-amount" style={labelStyle}>Deposit Amount ($)</label>
        <div style={{ display: 'flex', gap: '8px', marginTop: '8px' }}>
          {[50, 100, 250, 500].map(v => (
            <button key={v} type="button" onClick={() => setAmount(v)} style={{
              ...secondaryBtn,
              backgroundColor: amount === v ? BRAND_LIGHT : WHITE,
              borderColor: amount === v ? BRAND : BORDER,
              fontWeight: amount === v ? 600 : 400,
            }}>${v}</button>
          ))}
        </div>
        <input id="field-deposit-amount" type="number" value={amount} onChange={e => setAmount(parseInt(e.target.value) || 0)} min={50} style={{ ...inputStyle, marginTop: '12px' }} />
        <p style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '8px' }}>Minimum deposit: $50. Funds are used to pay for accepted swaps at {formatCents(150)}/swap.</p>
        <button type="submit" disabled={submitting || amount < 50} style={{ ...primaryBtn, marginTop: '16px', width: '100%', padding: '12px', opacity: (submitting || amount < 50) ? 0.7 : 1 }}>
          {submitting ? 'Processing...' : `Deposit ${formatCents(amount * 100)}`}
        </button>
      </form>
    </div>
  )
}

function BrandFeedbackWidget() {
  const [open, setOpen] = useState(false)
  const [body, setBody] = useState('')
  const [type, setType] = useState('feature')
  const [urgency, setUrgency] = useState('normal')
  const [sending, setSending] = useState(false)
  const [sent, setSent] = useState(false)

  useEffect(() => {
    if (sent) {
      const t = setTimeout(() => { setSent(false); setOpen(false) }, 1800)
      return () => clearTimeout(t)
    }
  }, [sent])

  const handleSubmit = async () => {
    if (!body.trim() || sending) return
    setSending(true)
    try {
      await api('/brand/feedback', {
        method: 'POST',
        body: JSON.stringify({ body: body.trim(), type, urgency }),
      })
      setBody('')
      setType('feature')
      setUrgency('normal')
      setSent(true)
    } catch {
      // silently fail
    } finally {
      setSending(false)
    }
  }

  const TYPES = [
    { key: 'bug', label: 'Bug' },
    { key: 'feature', label: 'Idea' },
    { key: 'other', label: 'Other' },
  ]

  const URGENCIES = [
    { key: 'low', label: 'Low' },
    { key: 'normal', label: 'Normal' },
    { key: 'critical', label: 'Urgent' },
  ]

  const canSend = !!body.trim() && !sending

  return (
    <>
      {/* FAB — bottom-right corner */}
      {!open && (
        <button
          onClick={() => setOpen(true)}
          aria-label="Send feedback"
          style={{
            position: 'fixed', bottom: '24px', right: '24px', zIndex: 50,
            width: '44px', height: '44px', display: 'flex', alignItems: 'center', justifyContent: 'center',
            backgroundColor: BRAND, color: WHITE, border: 'none', borderRadius: '50%',
            cursor: 'pointer', boxShadow: '0 2px 12px rgba(0,0,0,0.15)',
          }}
        >
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
            <path d="M9 18h6"/><path d="M10 22h4"/><path d="M12 2a7 7 0 0 0-4 12.7V17h8v-2.3A7 7 0 0 0 12 2z"/>
          </svg>
        </button>
      )}

      {/* Modal backdrop */}
      {open && (
        <div onClick={() => { if (!sending) setOpen(false) }} style={{ position: 'fixed', inset: 0, zIndex: 9998, backgroundColor: 'rgba(0,0,0,0.3)' }} />
      )}

      {/* Feedback panel */}
      {open && (
        <div style={{
          position: 'fixed', bottom: '24px', right: '24px', zIndex: 9999,
          width: '380px', maxWidth: 'calc(100vw - 48px)',
          backgroundColor: WHITE, borderRadius: '16px', border: `1px solid ${BORDER}`,
          boxShadow: '0 8px 32px rgba(0,0,0,0.12)', padding: '24px',
        }}>
          {sent ? (
            <div style={{ textAlign: 'center', padding: '16px 0' }}>
              <div style={{ fontSize: '28px', color: BRAND, marginBottom: '8px' }}>&#10003;</div>
              <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT }}>Got it!</div>
              <div style={{ fontFamily: FONT, fontSize: '13px', color: TEXT_SEC, marginTop: '4px' }}>Your feedback shapes what we build next.</div>
            </div>
          ) : (
            <>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '16px' }}>
                <div>
                  <div style={{ fontFamily: FONT, fontSize: '16px', fontWeight: 700, color: TEXT }}>Product Feedback</div>
                  <div style={{ fontFamily: FONT, fontSize: '12px', color: TEXT_SEC, marginTop: '2px' }}>Goes directly to the product team.</div>
                </div>
                <button onClick={() => setOpen(false)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: TEXT_SEC, fontSize: '18px', padding: '4px' }}>&times;</button>
              </div>

              {/* Type chips */}
              <div style={{ display: 'flex', gap: '8px', marginBottom: '12px' }}>
                {TYPES.map(t => (
                  <button key={t.key} onClick={() => setType(t.key)} style={{
                    padding: '6px 14px', borderRadius: '16px', fontFamily: FONT, fontSize: '12px', fontWeight: 600,
                    cursor: 'pointer',
                    border: type === t.key ? `1.5px solid ${BRAND}` : `1.5px solid ${BORDER}`,
                    backgroundColor: type === t.key ? BRAND_LIGHT : 'transparent',
                    color: type === t.key ? BRAND : TEXT_SEC,
                  }}>{t.label}</button>
                ))}
              </div>

              <textarea
                value={body}
                onChange={e => setBody(e.target.value)}
                placeholder={type === 'bug' ? 'What went wrong?' : type === 'feature' ? 'What would make the brand portal better?' : "What's on your mind?"}
                maxLength={10000}
                rows={3}
                style={{
                  width: '100%', padding: '10px 12px', fontFamily: FONT, fontSize: '14px', color: TEXT,
                  backgroundColor: BG, border: `1px solid ${BORDER}`, borderRadius: '10px',
                  outline: 'none', resize: 'none', minHeight: '80px', boxSizing: 'border-box',
                }}
              />

              {/* Urgency chips */}
              <div style={{ display: 'flex', gap: '8px', marginTop: '10px', marginBottom: '14px' }}>
                {URGENCIES.map(u => (
                  <button key={u.key} onClick={() => setUrgency(u.key)} style={{
                    padding: '6px 14px', borderRadius: '16px', fontFamily: FONT, fontSize: '12px', fontWeight: 600,
                    cursor: 'pointer',
                    border: urgency === u.key ? `1.5px solid ${BRAND}` : `1.5px solid ${BORDER}`,
                    backgroundColor: urgency === u.key ? BRAND_LIGHT : 'transparent',
                    color: urgency === u.key ? BRAND : TEXT_SEC,
                  }}>{u.label}</button>
                ))}
              </div>

              <button
                onClick={handleSubmit}
                disabled={!canSend}
                style={{
                  ...primaryBtn, width: '100%', padding: '10px',
                  opacity: canSend ? 1 : 0.5,
                  cursor: canSend ? 'pointer' : 'default',
                }}
              >
                {sending ? 'Sending...' : 'Send Feedback'}
              </button>
            </>
          )}
        </div>
      )}
    </>
  )
}

// =============================================================================
// SHARED STYLES
// =============================================================================

const primaryBtn: React.CSSProperties = {
  backgroundColor: BRAND, color: WHITE, border: 'none', borderRadius: '8px',
  fontFamily: FONT, fontSize: '14px', fontWeight: 600, cursor: 'pointer', padding: '8px 16px',
}

const secondaryBtn: React.CSSProperties = {
  backgroundColor: WHITE, color: TEXT, border: `1px solid ${BORDER}`, borderRadius: '8px',
  fontFamily: FONT, fontSize: '14px', fontWeight: 400, cursor: 'pointer', padding: '8px 16px',
}

const linkBtn: React.CSSProperties = {
  background: 'none', border: 'none', color: BRAND,
  fontFamily: FONT, fontSize: '14px', fontWeight: 600, cursor: 'pointer', padding: 0,
}

const smallBtn: React.CSSProperties = {
  background: 'none', border: `1px solid ${BORDER}`, borderRadius: '6px',
  fontFamily: FONT, fontSize: '12px', fontWeight: 500, cursor: 'pointer', padding: '8px 14px', color: TEXT_SEC,
}

const cardStyle: React.CSSProperties = {
  backgroundColor: WHITE, border: `1px solid ${BORDER}`, borderRadius: '12px', padding: '20px',
}

const inputStyle: React.CSSProperties = {
  width: '100%', padding: '10px 12px', border: `1px solid ${BORDER}`, borderRadius: '8px',
  fontFamily: FONT, fontSize: '14px', color: TEXT, outline: 'none',
}

const labelStyle: React.CSSProperties = {
  fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: TEXT_SEC, display: 'block', marginBottom: '4px',
}

const h1Style: React.CSSProperties = {
  fontFamily: FONT, fontSize: '24px', fontWeight: 700, color: TEXT,
}

const h2Style: React.CSSProperties = {
  fontFamily: FONT, fontSize: '16px', fontWeight: 600, color: TEXT,
}

const captionStyle: React.CSSProperties = {
  fontFamily: FONT, fontSize: '13px', color: TEXT_SEC,
}

const eyebrowStyle: React.CSSProperties = {
  fontFamily: FONT, fontSize: '13px', fontWeight: 600, color: TEXT_SEC, letterSpacing: '0.5px', textTransform: 'uppercase',
}

// The deal page's buttons: 44px tall, the primary filled, the other outlined.
const primaryBtn44: React.CSSProperties = {
  ...primaryBtn, minHeight: '44px', padding: '10px 20px', fontSize: '15px',
  display: 'inline-flex', alignItems: 'center', justifyContent: 'center', gap: '8px', whiteSpace: 'nowrap',
}

const outlineBtn: React.CSSProperties = {
  ...primaryBtn44, backgroundColor: WHITE, color: BRAND, border: `1.5px solid ${BRAND}`,
}

const statementTh: React.CSSProperties = {
  textAlign: 'left', padding: '10px 20px', fontSize: '13px', fontWeight: 600, color: TEXT_SEC, letterSpacing: '0.5px', textTransform: 'uppercase',
}

const statementTd: React.CSSProperties = {
  padding: '10px 20px', verticalAlign: 'top',
}

const thStyle: React.CSSProperties = {
  textAlign: 'left' as const, padding: '8px 12px', fontWeight: 600, color: TEXT_SEC,
}

const tdStyle: React.CSSProperties = {
  padding: '10px 12px', color: TEXT,
}
