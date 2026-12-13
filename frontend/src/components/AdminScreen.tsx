import { useState, useEffect, useRef } from 'react'
import { ScreenTransition } from './ScreenTransition'
import { BrandDealDeepDive } from './BrandDealDeepDive'
import { fetchAPI } from '../api'
import {
  FONT,
  pageStyles,
} from '../styles'
import {
  BusinessMetricsTab,
  ChurnRiskTab,
  CohortsTab,
  MarketplaceHealthTab,
  FeedbackTab,
  OverviewTab,
} from './admin'
import { OpenPayouts } from './admin/OpenPayouts'
import type {
  AdminData, AnalyticsData, Deal, Payout,
  BusinessMetricsData, ChurnRiskData, CohortData,
  MarketplaceHealthData, FeedbackItem, AdminTab,
} from './admin'

interface AdminScreenProps {
  showToast: (msg: string, type?: 'success' | 'error') => void
  renderHeader: () => React.ReactNode
  renderToast: () => React.ReactNode
  transitionStyle: React.CSSProperties
}

const TABS: { key: AdminTab; label: string }[] = [
  { key: 'overview', label: 'Overview' },
  { key: 'business', label: 'Metrics' },
  { key: 'churn', label: 'Churn' },
  { key: 'cohorts', label: 'Cohorts' },
  { key: 'marketplace', label: 'Health' },
  { key: 'feedback', label: 'Feedback' },
]

// Shown in place of a lazy tab whose load failed. Retry is the only way to ask again.
function TabLoadFailed({ onRetry }: { onRetry: () => void }) {
  return (
    <div style={{ textAlign: 'center', padding: '40px 0' }}>
      <div role="alert" style={{ fontFamily: FONT, fontSize: '15px', color: 'var(--text-secondary)', marginBottom: '12px' }}>
        Could not load.
      </div>
      <button onClick={onRetry} style={{
        minHeight: '44px', minWidth: '44px', padding: '0 20px', borderRadius: '8px', border: '1px solid var(--border)',
        backgroundColor: 'var(--surface)', color: 'var(--text)',
        fontFamily: FONT, fontSize: '15px', fontWeight: 600, cursor: 'pointer',
      }}>Retry</button>
    </div>
  )
}

export function AdminScreen({
  showToast, renderHeader, renderToast, transitionStyle,
}: AdminScreenProps) {
  const [adminDays, setAdminDays] = useState(30)
  const [adminData, setAdminData] = useState<AdminData | null>(null)
  const [analyticsData, setAnalyticsData] = useState<AnalyticsData | null>(null)
  const [adminDeals, setAdminDeals] = useState<Deal[]>([])
  const [adminPayouts, setAdminPayouts] = useState<Payout[]>([])
  // Bumped when a payout starts, so the Sending list reloads.
  const [openPayoutsKey, setOpenPayoutsKey] = useState(0)
  // Through fetchAPI, so the Rally (Clerk) Bearer token goes along.
  const loadAdminPayouts = () => {
    fetchAPI<Payout[]>('/api/admin/payouts')
      .then(data => { if (Array.isArray(data)) setAdminPayouts(data) })
      .catch(e => console.warn('[load] admin payouts failed:', e))
  }
  // Both payout lists change together (a start, a failed payout, a 409).
  const refreshPayouts = () => { loadAdminPayouts(); setOpenPayoutsKey(k => k + 1) }
  const [deepDiveDealId, setDeepDiveDealId] = useState<number | null>(null)

  // Tab navigation
  const [activeTab, setActiveTab] = useState<AdminTab>('overview')

  // L5 Business Learning state
  const [businessMetrics, setBusinessMetrics] = useState<BusinessMetricsData | null>(null)
  const [churnRisk, setChurnRisk] = useState<ChurnRiskData | null>(null)
  const [cohortData, setCohortData] = useState<CohortData | null>(null)
  const [marketplaceHealth, setMarketplaceHealth] = useState<MarketplaceHealthData | null>(null)
  const [businessLoading, setBusinessLoading] = useState(false)
  const [churnLoading, setChurnLoading] = useState(false)
  const [cohortLoading, setCohortLoading] = useState(false)
  const [marketplaceLoading, setMarketplaceLoading] = useState(false)
  const [feedbackItems, setFeedbackItems] = useState<FeedbackItem[] | null>(null)
  const [feedbackLoading, setFeedbackLoading] = useState(false)
  const [feedbackFilter, setFeedbackFilter] = useState<string>('all')
  const [unresolvedFeedbackCount, setUnresolvedFeedbackCount] = useState(0)

  // A lazy tab is tried once (Metrics once per period). fetchAPI answers null on a failure, so
  // without this record "no data, not loading" sends the request again, for as long as the tab
  // is open. A failed tab says so and asks again only when the admin taps Retry.
  const attempted = useRef(new Set<string>())
  const [failed, setFailed] = useState<Partial<Record<AdminTab, boolean>>>({})
  const markFailed = (tab: AdminTab) => setFailed(prev => ({ ...prev, [tab]: true }))
  const retry = (tab: AdminTab, key: string) => {
    attempted.current.delete(key)
    setFailed(prev => ({ ...prev, [tab]: false }))
  }
  // The failure line stands in for the tab only while there is nothing to show and nothing in flight.
  const loadFailed = (tab: AdminTab, hasData: boolean, loading: boolean) => !!failed[tab] && !hasData && !loading

  // Original data fetching
  useEffect(() => {
    fetchAPI(`/api/admin/dashboard?days=${adminDays}`)
      .then(data => { if (data) setAdminData(data as unknown as AdminData) })
      .catch(e => console.warn('[load] admin dashboard failed:', e))
    fetchAPI(`/api/admin/analytics?days=${adminDays}`)
      .then(data => { if (data) setAnalyticsData(data as unknown as AnalyticsData) })
      .catch(e => console.warn('[load] admin analytics failed:', e))
    fetch('/api/admin/deals').then(r => r.ok ? r.json() : []).then(setAdminDeals).catch(() => {})
    loadAdminPayouts()
  }, [adminDays])

  // Eagerly load unresolved feedback count for badge
  useEffect(() => {
    fetchAPI('/api/admin/feedback')
      .then(data => {
        if (Array.isArray(data)) {
          const items = data as unknown as FeedbackItem[]
          setUnresolvedFeedbackCount(items.filter(f => f.status === 'new').length)
        }
      })
      .catch(() => {})
  }, [])

  // Lazy-load L5 data when tab is selected
  // Each effect also depends on its failed flag, so Retry (which clears the flag) runs it again.
  useEffect(() => {
    const key = `business:${adminDays}`
    if (activeTab === 'business' && !businessMetrics && !businessLoading && !attempted.current.has(key)) {
      attempted.current.add(key)
      setBusinessLoading(true)
      fetchAPI(`/api/admin/business-metrics?days=${adminDays}`)
        .then(data => { if (data) setBusinessMetrics(data as unknown as BusinessMetricsData); else markFailed('business') })
        .catch(e => { console.warn('[load] business metrics failed:', e); markFailed('business') })
        .finally(() => setBusinessLoading(false))
    }
  }, [activeTab, adminDays, businessMetrics, businessLoading, failed.business])

  useEffect(() => {
    if (activeTab === 'churn' && !churnRisk && !churnLoading && !attempted.current.has('churn')) {
      attempted.current.add('churn')
      setChurnLoading(true)
      fetchAPI('/api/admin/churn-risk')
        .then(data => { if (data) setChurnRisk(data as unknown as ChurnRiskData); else markFailed('churn') })
        .catch(e => { console.warn('[load] churn risk failed:', e); markFailed('churn') })
        .finally(() => setChurnLoading(false))
    }
  }, [activeTab, churnRisk, churnLoading, failed.churn])

  useEffect(() => {
    if (activeTab === 'cohorts' && !cohortData && !cohortLoading && !attempted.current.has('cohorts')) {
      attempted.current.add('cohorts')
      setCohortLoading(true)
      fetchAPI('/api/admin/cohort-analysis')
        .then(data => { if (data) setCohortData(data as unknown as CohortData); else markFailed('cohorts') })
        .catch(e => { console.warn('[load] cohort analysis failed:', e); markFailed('cohorts') })
        .finally(() => setCohortLoading(false))
    }
  }, [activeTab, cohortData, cohortLoading, failed.cohorts])

  useEffect(() => {
    if (activeTab === 'marketplace' && !marketplaceHealth && !marketplaceLoading && !attempted.current.has('marketplace')) {
      attempted.current.add('marketplace')
      setMarketplaceLoading(true)
      fetchAPI('/api/admin/marketplace-health')
        .then(data => { if (data) setMarketplaceHealth(data as unknown as MarketplaceHealthData); else markFailed('marketplace') })
        .catch(e => { console.warn('[load] marketplace health failed:', e); markFailed('marketplace') })
        .finally(() => setMarketplaceLoading(false))
    }
  }, [activeTab, marketplaceHealth, marketplaceLoading, failed.marketplace])

  // Lazy-load feedback
  useEffect(() => {
    if (activeTab === 'feedback' && !feedbackItems && !feedbackLoading && !attempted.current.has('feedback')) {
      attempted.current.add('feedback')
      setFeedbackLoading(true)
      fetchAPI('/api/admin/feedback')
        .then(data => {
          if (data) {
            const items = data as unknown as FeedbackItem[]
            setFeedbackItems(items)
            setUnresolvedFeedbackCount(items.filter(f => f.status === 'new').length)
          } else {
            markFailed('feedback')
          }
        })
        .catch(e => { console.warn('[load] feedback failed:', e); markFailed('feedback') })
        .finally(() => setFeedbackLoading(false))
    }
  }, [activeTab, feedbackItems, feedbackLoading, failed.feedback])

  // A new period starts the period's tabs over: no data, no failure, nothing tried. Feedback is
  // not tied to the period and keeps its record. This runs in the click, not in an effect, so the
  // next render sees all of it at once; an effect declared after the lazy ones would run after
  // them in the same commit and wipe the record of a request they had just started.
  const changePeriod = (days: number) => {
    if (days === adminDays) return
    setBusinessMetrics(null)
    setChurnRisk(null)
    setCohortData(null)
    setMarketplaceHealth(null)
    for (const key of Array.from(attempted.current)) {
      if (key !== 'feedback') attempted.current.delete(key)
    }
    setFailed(prev => ({ ...prev, business: false, churn: false, cohorts: false, marketplace: false }))
    setAdminDays(days)
  }

  const dayOptions = [7, 30, 90]

  return (
    <ScreenTransition style={transitionStyle}>
    <div style={pageStyles.page}>
      {renderHeader()}
      <div style={{ ...pageStyles.listArea, padding: '20px' }}>
        {/* Tab navigation */}
        <div style={{
          display: 'flex', gap: '4px', marginBottom: '16px',
          overflowX: 'auto', WebkitOverflowScrolling: 'touch',
          msOverflowStyle: 'none' as React.CSSProperties['msOverflowStyle'],
        }}>
          {TABS.map(tab => (
            <button
              key={tab.key}
              onClick={() => setActiveTab(tab.key)}
              style={{
                padding: '6px 12px', borderRadius: '16px', border: 'none',
                backgroundColor: activeTab === tab.key ? 'var(--brand)' : 'color-mix(in srgb, var(--border) 50%, transparent)',
                color: activeTab === tab.key ? '#fff' : 'var(--text)',
                fontFamily: FONT, fontSize: '13px', fontWeight: 600,
                cursor: 'pointer', whiteSpace: 'nowrap' as const,
                flexShrink: 0,
                transition: 'background-color 0.2s, color 0.2s',
              }}
            >
              {tab.label}
              {tab.key === 'feedback' && unresolvedFeedbackCount > 0 && (
                <span style={{
                  marginLeft: '4px',
                  minWidth: '16px',
                  height: '16px',
                  borderRadius: '8px',
                  backgroundColor: activeTab === 'feedback' ? '#fff' : 'var(--error)',
                  color: activeTab === 'feedback' ? 'var(--brand)' : '#fff',
                  fontSize: '10px',
                  fontWeight: 700,
                  display: 'inline-flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  padding: '0 4px',
                }}>{unresolvedFeedbackCount}</span>
              )}
            </button>
          ))}
        </div>

        {/* Time period selector */}
        <div style={{ display: 'flex', gap: '8px', marginBottom: '20px' }}>
          {dayOptions.map(d => (
            <button key={d} onClick={() => changePeriod(d)} style={{
              flex: 1, padding: '8px', borderRadius: '8px', border: '1px solid var(--border)',
              backgroundColor: adminDays === d ? 'var(--brand)' : 'var(--surface)', color: adminDays === d ? '#fff' : 'var(--text)',
              fontFamily: FONT, fontSize: '15px', fontWeight: 600, cursor: 'pointer',
            }}>{d}d</button>
          ))}
        </div>

        {/* Tab content */}
        {activeTab === 'business' && (loadFailed('business', !!businessMetrics, businessLoading)
          ? <TabLoadFailed onRetry={() => retry('business', `business:${adminDays}`)} />
          : <BusinessMetricsTab loading={businessLoading} data={businessMetrics} />)}
        {activeTab === 'churn' && (loadFailed('churn', !!churnRisk, churnLoading)
          ? <TabLoadFailed onRetry={() => retry('churn', 'churn')} />
          : <ChurnRiskTab loading={churnLoading} data={churnRisk} />)}
        {activeTab === 'cohorts' && (loadFailed('cohorts', !!cohortData, cohortLoading)
          ? <TabLoadFailed onRetry={() => retry('cohorts', 'cohorts')} />
          : <CohortsTab loading={cohortLoading} data={cohortData} />)}
        {activeTab === 'marketplace' && (loadFailed('marketplace', !!marketplaceHealth, marketplaceLoading)
          ? <TabLoadFailed onRetry={() => retry('marketplace', 'marketplace')} />
          : <MarketplaceHealthTab loading={marketplaceLoading} data={marketplaceHealth} />)}
        {activeTab === 'feedback' && (loadFailed('feedback', !!feedbackItems, feedbackLoading)
          ? <TabLoadFailed onRetry={() => retry('feedback', 'feedback')} />
          : (
            <FeedbackTab
              loading={feedbackLoading}
              items={feedbackItems}
              filter={feedbackFilter}
              onFilterChange={setFeedbackFilter}
              onItemsChange={setFeedbackItems}
              onUnresolvedCountChange={setUnresolvedFeedbackCount}
              showToast={showToast}
            />
          ))}
        {activeTab === 'overview' && (
          <OverviewTab
            adminData={adminData}
            analyticsData={analyticsData}
            deals={adminDeals}
            payouts={adminPayouts}
            onDealsChange={setAdminDeals}
            onPayoutsChange={u => { setAdminPayouts(u); setOpenPayoutsKey(k => k + 1) }}
            onRefreshPayouts={refreshPayouts}
            onDeepDive={setDeepDiveDealId}
            showToast={showToast}
          />
        )}
        {activeTab === 'overview' && adminData && <OpenPayouts refreshKey={openPayoutsKey} showToast={showToast} onChanged={refreshPayouts} />}
      </div>
      {renderToast()}
      {deepDiveDealId !== null && (
        <BrandDealDeepDive dealId={deepDiveDealId} onClose={() => setDeepDiveDealId(null)} />
      )}
    </div>
    </ScreenTransition>
  )
}
