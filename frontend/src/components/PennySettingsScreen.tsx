import { useRef, useState } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { PennyInsightsCard } from './PennyInsightsCard'
import { ToggleSwitch } from './ToggleSwitch'
import { DietarySheet } from './DietarySheet'
import { HouseholdNudges } from './HouseholdNudges'
import { fetchAction } from '../api'
import { FONT, FONT_2XS, FONT_XS, FONT_SM, FONT_MD, pageStyles } from '../styles'

interface PennySettingsProps {
  pennySlider: number
  pennyAutotune: boolean
  storeOrderEnabled: boolean
  /** "Show sponsored deals": the server offers no paid swap while this is off. */
  pennyDeals?: boolean
  onDealsToggle?: () => void
  onSliderChange: (val: number) => void
  onAutotuneToggle: () => void
  onStoreOrderToggle: () => void
  track: (event: string, props?: Record<string, unknown>) => void
  showToast?: (msg: string, type?: 'success' | 'error') => void
}

/** Penny's settings, a section of the Profile screen (no page chrome of its own). */
export function PennySettings({
  pennySlider, pennyAutotune, storeOrderEnabled, pennyDeals = false,
  onSliderChange, onAutotuneToggle, onStoreOrderToggle, onDealsToggle = () => {},
  track, showToast,
}: PennySettingsProps) {
  const sliderSaveTimeout = useRef<ReturnType<typeof setTimeout> | null>(null)
  // The last value the server holds, so a failed save can put the slider back.
  const savedSlider = useRef(pennySlider)
  const [showInsights, setShowInsights] = useState(false)
  const [showDietary, setShowDietary] = useState(false)

  // Every failed settings save says so (DESIGN_SPEC "Settings", FE-13).
  const saveFailed = () => showToast?.('Something went wrong. Try again.', 'error')

  const saveSlider = (val: number) => {
    if (!sliderSaveTimeout.current) savedSlider.current = pennySlider
    onSliderChange(val)
    if (sliderSaveTimeout.current) clearTimeout(sliderSaveTimeout.current)
    const timer: ReturnType<typeof setTimeout> = setTimeout(async () => {
      // fetchAction reports { ok, status }. fetchAPI answers null for every failure, so a
      // failed save looked saved. A 401 is the session-expired handler's to announce.
      const r = await fetchAction('/api/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ penny_slider: val }),
      })
      if (sliderSaveTimeout.current === timer) sliderSaveTimeout.current = null
      if (r.ok) { savedSlider.current = val; return }
      if (r.status === 401) return
      // A failed save goes back to what is saved, so the slider never shows a
      // setting Penny does not have (owner decision 2026-12-13). A newer move
      // still waiting to save decides for itself.
      if (sliderSaveTimeout.current === null) onSliderChange(savedSlider.current)
      saveFailed()
    }, 400)
    sliderSaveTimeout.current = timer
  }

  return (
        <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>

          {/* Penny (top) */}
          <div style={{ display: 'flex', alignItems: 'center', gap: '14px' }}>
            <PennyAvatar size={40} />
            <div>
              <div style={{ fontFamily: FONT, fontSize: FONT_MD, fontWeight: 600, color: 'var(--text)' }}>Penny</div>
              <div style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)', marginTop: '2px' }}>Your household's shopping list</div>
            </div>
            <div style={{ marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: '16px' }}>
              <a href="mailto:penny@list.groflo.io" style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', width: '44px', height: '44px', borderRadius: '50%', backgroundColor: 'var(--bg)', textDecoration: 'none' }} aria-label="Email Penny">
                <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M4 4h16c1.1 0 2 .9 2 2v12c0 1.1-.9 2-2 2H4c-1.1 0-2-.9-2-2V6c0-1.1.9-2 2-2z"/><polyline points="22,6 12,13 2,6"/></svg>
              </a>
            </div>
          </div>

          {/* Divider */}
          <div style={{ height: '1px', backgroundColor: 'var(--border)', margin: '4px 0' }} />

          {/* Learn from my choices toggle */}
          <div role="button" tabIndex={0} onClick={onAutotuneToggle} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onAutotuneToggle() } }} aria-label="Toggle learn from my choices" style={pageStyles.settingsCard}>
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M12 2a7 7 0 0 1 7 7c0 2.38-1.19 4.47-3 5.74V17a1 1 0 0 1-1 1h-6a1 1 0 0 1-1-1v-2.26C6.19 13.47 5 11.38 5 9a7 7 0 0 1 7-7z"/><path d="M9 21h6"/><path d="M10 17v-2.5"/><path d="M14 17v-2.5"/>
            </svg>
            <div style={{ flex: 1 }}>
              <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)' }}>Learn from my choices</div>
              <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', marginTop: '1px' }}>Penny remembers your brand preferences over time</div>
            </div>
            <ToggleSwitch value={pennyAutotune} onChange={onAutotuneToggle} label="Learn from my choices" />
          </div>

          {/* Reorder list by how I shop toggle */}
          <div role="button" tabIndex={0} onClick={onStoreOrderToggle} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onStoreOrderToggle() } }} aria-label="Toggle reorder list by how I shop" style={pageStyles.settingsCard}>
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <line x1="8" y1="6" x2="21" y2="6"/><line x1="8" y1="12" x2="21" y2="12"/><line x1="8" y1="18" x2="21" y2="18"/><line x1="3" y1="6" x2="3.01" y2="6"/><line x1="3" y1="12" x2="3.01" y2="12"/><line x1="3" y1="18" x2="3.01" y2="18"/>
            </svg>
            <div style={{ flex: 1 }}>
              <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)' }}>Reorder list by how I shop</div>
              <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', marginTop: '1px' }}>Penny learns your aisle pattern at each store</div>
            </div>
            <ToggleSwitch value={storeOrderEnabled} onChange={onStoreOrderToggle} label="Reorder list by how I shop" />
          </div>

          {/* Show sponsored deals: a real opt-in, enforced on the server */}
          <div role="button" tabIndex={0} onClick={onDealsToggle} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onDealsToggle() } }} aria-label="Toggle show sponsored deals" style={pageStyles.settingsCard}>
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M20.59 13.41l-7.17 7.17a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82z"/><line x1="7" y1="7" x2="7.01" y2="7"/>
            </svg>
            <div style={{ flex: 1 }}>
              <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)' }}>Show sponsored deals</div>
              <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', marginTop: '1px' }}>Brands pay to suggest a swap. Each one is labeled.</div>
            </div>
            <ToggleSwitch value={pennyDeals} onChange={onDealsToggle} label="Show sponsored deals" />
          </div>

          {/* Household nudges (web push): off by default, two nudges only */}
          <HouseholdNudges showToast={showToast} />

          {/* Allergies and diets (G30): the same sheet as Penny's onboarding question */}
          <button
            type="button"
            onClick={() => setShowDietary(true)}
            style={{ ...pageStyles.settingsCard, border: 'none', width: '100%', minHeight: '44px', textAlign: 'left' as const }}
          >
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/>
            </svg>
            <div style={{ flex: 1 }}>
              <div style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)' }}>Allergies and diets</div>
              <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', marginTop: '1px' }}>Penny keeps these out of your swaps</div>
            </div>
          </button>
          <DietarySheet
            open={showDietary}
            onClose={() => setShowDietary(false)}
            onSaved={() => { setShowDietary(false); showToast?.("Got it. I'll remember that.") }}
            onFailed={saveFailed}
          />

          {/* "What Penny Knows" — only visible when autotune is ON */}
          {pennyAutotune && (
            <>
              {!showInsights ? (
                <button
                  onClick={() => setShowInsights(true)}
                  style={{
                    width: '100%', padding: '10px 16px',
                    background: 'none', border: '1px solid var(--border)',
                    borderRadius: '10px', cursor: 'pointer',
                    display: 'flex', alignItems: 'center', gap: '8px',
                    fontFamily: FONT, fontSize: FONT_XS, color: 'var(--brand)',
                  }}
                >
                  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                    <circle cx="12" cy="12" r="10"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/>
                  </svg>
                  What Penny knows about you
                </button>
              ) : (
                <PennyInsightsCard
                  onClose={() => setShowInsights(false)}
                  track={track}
                />
              )}
            </>
          )}

          {/* Slider — only visible when autotune is OFF */}
          <div style={{
            maxHeight: pennyAutotune ? 0 : '200px',
            opacity: pennyAutotune ? 0 : 1,
            overflow: pennyAutotune ? 'hidden' : 'visible',
            // Hidden, not only faded: a collapsed slider takes no focus and is not read aloud.
            visibility: pennyAutotune ? 'hidden' : 'visible',
            transition: 'max-height 0.3s ease, opacity 0.25s ease, visibility 0.25s',
            pointerEvents: pennyAutotune ? 'none' : 'auto',
          }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '12px' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                  <polyline points="17 1 21 5 17 9"/><path d="M3 11V9a4 4 0 0 1 4-4h14"/><polyline points="7 23 3 19 7 15"/><path d="M21 13v2a4 4 0 0 1-4 4H3"/>
                </svg>
                <div>
                  <div style={{ fontFamily: FONT, fontSize: FONT_XS, fontWeight: 600, color: 'var(--text)' }}>Convenience</div>
                  <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)' }}>Just grab my usual</div>
                </div>
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                <div style={{ textAlign: 'right' }}>
                  <div style={{ fontFamily: FONT, fontSize: FONT_XS, fontWeight: 600, color: 'var(--text)' }}>Savings</div>
                  <div style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)' }}>Help me save</div>
                </div>
                <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="var(--text)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M20.59 13.41l-7.17 7.17a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82z"/><line x1="7" y1="7" x2="7.01" y2="7"/><text data-icon-glyph x="13" y="11" fontSize="7" fontWeight="bold" fill="var(--text)" stroke="none" fontFamily="sans-serif">%</text>
                </svg>
              </div>
            </div>
            <input
              type="range"
              min={0}
              max={100}
              value={pennySlider}
              aria-label="Convenience versus savings preference"
              onChange={e => saveSlider(Number(e.target.value))}
              style={{
                width: '100%', height: '6px', appearance: 'none', WebkitAppearance: 'none',
                background: `linear-gradient(to right, var(--brand) 0%, var(--brand) ${pennySlider}%, var(--border) ${pennySlider}%, var(--border) 100%)`,
                borderRadius: '3px', outline: 'none', cursor: 'pointer',
                padding: '10px 0', margin: 0,
              }}
            />
            <p style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', marginTop: '8px', textAlign: 'center' as const }}>
              {pennySlider <= 33
                ? 'Penny sticks to your usual picks'
                : pennySlider < 67
                  ? 'Penny suggests a mix of favorites and new finds'
                  : 'Penny loves trying new brands and products'}
            </p>
          </div>

        </div>
  )
}
