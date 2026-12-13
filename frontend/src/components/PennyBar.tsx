import React, { useState, useEffect, useRef, useCallback } from 'react'
import { PennyAvatar } from './PennyAvatar'
import { FONT, FONT_2XS, FONT_XS, FONT_MD, layout, buttons as btnUtils } from '../styles'
import { haptic } from '../haptics'

// Auto-submit debounce delay in ms. Long enough for one-handed typing (FIX_LIST row 43).
const AUTO_SUBMIT_DELAY = 3000

// SVG circle circumference for the progress ring (r=15)
const RING_CIRCUMFERENCE = 2 * Math.PI * 15 // ~94.25

// Words that indicate a command or question — do NOT auto-submit these
const COMMAND_PREFIXES = [
  'remove', 'delete', 'check', 'uncheck', 'save', 'load', 'what', 'how',
  'why', 'where', 'when', 'who', 'show', 'help', 'clear', 'undo',
  'rename', 'edit', 'change', 'update', 'set', 'create', 'list',
  'invite', 'share', 'join', 'leave', 'find', 'search', 'tell',
  'can', 'could', 'would', 'should', 'is', 'are', 'do', 'does',
  'dinner', 'lunch', 'breakfast', 'supper', 'meal', 'recipe',
  'cook', 'make', 'bake', 'prepare', 'plan', 'menu',
]

// Words anywhere in the input that indicate a meal/recipe phrase — do NOT auto-submit
const MEAL_WORDS = new Set([
  'dinner', 'lunch', 'breakfast', 'supper', 'meal', 'recipe',
  'cook', 'cooking', 'bake', 'baking', 'prepare', 'menu',
  'tonight', 'serving', 'servings',
])

// Inject keyframes for auto-submit ring once at module load
if (typeof document !== 'undefined' && !document.getElementById('penny-autosubmit-css')) {
  const style = document.createElement('style')
  style.id = 'penny-autosubmit-css'
  style.textContent = `
    @keyframes pennyAutoSubmitRing {
      from { stroke-dashoffset: ${RING_CIRCUMFERENCE}; }
      to   { stroke-dashoffset: 0; }
    }
  `
  document.head.appendChild(style)
}

/**
 * Returns true if the input looks like a simple grocery item that can be auto-submitted.
 * Heuristic: 1-4 words, no question marks, doesn't start with a command verb.
 * It sends 3s after the last keystroke; each keystroke restarts the wait.
 */
function looksLikeSimpleItem(text: string): boolean {
  const trimmed = text.trim()
  if (!trimmed) return false
  // No question marks anywhere
  if (trimmed.includes('?')) return false
  // Must be 1-4 words
  const words = trimmed.split(/\s+/)
  if (words.length < 1 || words.length > 4) return false
  // First word must not be a command/question word
  const firstWord = words[0].toLowerCase().replace(/[^a-z]/g, '')
  if (COMMAND_PREFIXES.includes(firstWord)) return false
  // No commas (likely multiple items — let user submit manually or keep typing)
  if (trimmed.includes(',')) return false
  // Any word matching a meal/recipe keyword means this is likely a meal phrase, not a simple item
  if (words.some(w => MEAL_WORDS.has(w.toLowerCase()))) return false
  return true
}

// Brand disambiguation item from the parse response
export interface DisambigItem {
  product_category: string
  current_brand: string
  alternatives: string[]
  auto_assigned?: boolean
}

interface PennyBarProps {
  // Penny text display
  pennyText: string
  pennyTyping: boolean
  buttons: Array<{ label: string; onClick: () => void }>
  // Toast state (affects background color)
  toastError: boolean
  // Keyboard
  keyboardOpen: boolean
  // Brand disambiguation
  disambig: DisambigItem[]
  disambigIndex: number
  onBrandPick: (brand: string) => void
  onSkipDisambig: () => void
  // Photo thumbnails
  pendingImages: string[]
  onRemoveImage: (index: number) => void
  // Chat input
  chatText: string
  onChatTextChange: (text: string) => void
  chatLoading: boolean
  onSend: () => void
  onPaste: (e: React.ClipboardEvent) => void
  onAddPhoto: () => void
  onOpenCamera: () => void
  // Auto-submit: enabled when not in special input modes (disambiguation, name input, etc.)
  autoSubmitEnabled?: boolean
  // Optional custom placeholder for the chat input
  placeholder?: string
  // Refs (forwarded)
  chatInputRef: React.RefObject<HTMLTextAreaElement | null>
}

const btnStyle: React.CSSProperties = {
  background: 'var(--brand)', border: 'none', color: '#fff', fontFamily: FONT,
  fontSize: FONT_2XS, fontWeight: 600, cursor: 'pointer',
  padding: '5px 12px', borderRadius: '12px', flexShrink: 0,
}

// Penny's action buttons (Undo, Review, ...): the pill above is what shows; the button around it is
// a 44 x 44 px hit area (G28). The negative margin keeps the bar's height as it was; it stays
// within the 8px padding around the buttons, so the overflow-hidden bar never clips the hit area.
const actionBtnStyle: React.CSSProperties = {
  minHeight: '44px', minWidth: '44px', margin: '-8px 0', padding: 0,
  background: 'transparent', border: 'none', cursor: 'pointer', flexShrink: 0,
  display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
}

// A brand choice: the same 44 x 44 px hit area around a pill as the action buttons (FIX_LIST row 44).
const quietPill: React.CSSProperties = { background: 'transparent', color: 'var(--text)', border: '1px solid var(--border)' }
function Chip({ onClick, ariaLabel, pad, pill, children }: {
  onClick: () => void; ariaLabel?: string; pad: string; pill?: React.CSSProperties; children: React.ReactNode
}) {
  return (
    <button onClick={onClick} aria-label={ariaLabel} style={{ ...actionBtnStyle, margin: 0 }}>
      <span style={{ ...btnStyle, display: 'inline-block', padding: pad, whiteSpace: 'nowrap', ...pill }}>{children}</span>
    </button>
  )
}

const chatBarStyle: React.CSSProperties = {
  flexShrink: 0,
  padding: '6px 6px 6px 2px',
  paddingBottom: '6px',
  backgroundColor: 'var(--surface)',
  borderTop: '1.5px solid var(--border)',
  boxShadow: '0 -1px 4px rgba(0,0,0,0.03)',
}

const chatPillStyle: React.CSSProperties = {
  flex: 1, display: 'flex', alignItems: 'flex-end',
  backgroundColor: 'var(--bg)', border: '1.5px solid var(--border)',
  borderRadius: '24px', overflow: 'hidden', minWidth: 0,
}

const chatInputStyle: React.CSSProperties = {
  flex: 1, padding: '8px 12px', fontSize: FONT_MD, fontFamily: FONT,
  color: 'var(--text)', backgroundColor: 'transparent', border: 'none', outline: 'none', minWidth: 0,
}

const chatSendStyle = (active: boolean): React.CSSProperties => ({
  ...layout.rowCenter,
  flexShrink: 0, width: '44px', height: '44px', borderRadius: '50%',
  backgroundColor: 'transparent', color: active ? 'var(--brand)' : 'var(--text-secondary)',
  border: 'none', cursor: active ? 'pointer' : 'default',
  transition: 'color 0.15s',
})

export function PennyBar({
  pennyText, pennyTyping, buttons, toastError,
  keyboardOpen, disambig, disambigIndex, onBrandPick, onSkipDisambig,
  pendingImages, onRemoveImage,
  chatText, onChatTextChange, chatLoading, onSend, onPaste, onAddPhoto, onOpenCamera,
  autoSubmitEnabled = true,
  placeholder: customPlaceholder,
  chatInputRef,
}: PennyBarProps) {
  const [showAltsForAuto, setShowAltsForAuto] = useState(false)
  const hasDisambig = disambig.length > 0 && disambigIndex < disambig.length
  const bgColor = toastError ? 'var(--error-bg, #FEE2E2)' : 'var(--penny-bg, #F5F3EF)'
  const textColor = toastError ? 'var(--error, #DC2626)' : 'var(--text)'
  const canSend = (!!chatText.trim() || pendingImages.length > 0) && !chatLoading

  // --- Auto-submit debounce logic ---
  const autoSubmitTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [autoSubmitProgress, setAutoSubmitProgress] = useState(false)
  // Stable ref for onSend so the timer callback always calls the latest version
  const onSendRef = useRef(onSend)
  onSendRef.current = onSend

  // Auto-send only while the caret sits at the end of the text with nothing selected, so a
  // shopper editing the middle of "whole milk" is never sent mid-edit.
  const caretAtEnd = () => {
    const el = chatInputRef.current
    // Not focused: nobody is editing, so the caret does not matter.
    if (!el || document.activeElement !== el) return true
    return el.selectionStart === el.selectionEnd && el.selectionEnd === el.value.length
  }

  const clearAutoSubmit = useCallback(() => {
    if (autoSubmitTimer.current) {
      clearTimeout(autoSubmitTimer.current)
      autoSubmitTimer.current = null
    }
    setAutoSubmitProgress(false)
  }, [])

  useEffect(() => {
    // Clear any pending timer whenever input changes, loading state changes, or feature is disabled
    clearAutoSubmit()

    const shouldAutoSubmit =
      autoSubmitEnabled &&
      !chatLoading &&
      !hasDisambig &&
      pendingImages.length === 0 &&
      looksLikeSimpleItem(chatText)

    if (shouldAutoSubmit) {
      setAutoSubmitProgress(true)
      autoSubmitTimer.current = setTimeout(() => {
        autoSubmitTimer.current = null
        setAutoSubmitProgress(false)
        if (!caretAtEnd()) return
        // Confirm the hands-free auto-add with a soft pulse synced to the ring
        // completing, so the "Penny added it for you" moment is felt, not silent.
        haptic.tap()
        onSendRef.current()
      }, AUTO_SUBMIT_DELAY)
    }

    return () => {
      if (autoSubmitTimer.current) {
        clearTimeout(autoSubmitTimer.current)
        autoSubmitTimer.current = null
      }
    }
  }, [chatText, chatLoading, autoSubmitEnabled, hasDisambig, pendingImages.length, clearAutoSubmit])

  // Hide Penny text when keyboard is open and no disambiguation active
  const hidePennyText = keyboardOpen && !hasDisambig && !pennyTyping

  // Penny's face: twice the old size (28 → 56; 24 → 48 while typing).
  const face = keyboardOpen ? 48 : 56
  // Where text and buttons start: past her face.
  const indent = (extra: number) => face + extra

  return (
    <>
      {/* Penny text + brand disambiguation */}
      <div role="region" aria-label="Penny" style={{ flexShrink: 0, backgroundColor: bgColor, borderTop: '1px solid var(--border)', overflow: 'hidden', boxShadow: '0 -4px 16px rgba(0,0,0,0.08)', position: 'relative' as const, zIndex: 2 }}>
        {!hidePennyText && (
        <div style={{ padding: keyboardOpen ? '4px 12px' : '8px 14px', transition: 'padding 200ms ease' }}>
          <div style={{ ...layout.rowGap, alignItems: 'center' }}>
            <PennyAvatar size={face} mood={pennyTyping ? 'thinking' : 'default'} />
            <span style={{
              flex: 1, fontFamily: FONT, fontSize: keyboardOpen ? FONT_2XS : FONT_XS,
              // Room for two lines from Penny, so her words never move the bar.
              lineHeight: 1.4, minHeight: '2.8em',
              display: '-webkit-box' as const, alignContent: 'center',
              color: textColor, fontWeight: 500,
              WebkitLineClamp: 2,
              WebkitBoxOrient: 'vertical' as const, overflow: 'hidden',
              transition: 'font-size 200ms ease',
            }}>
              {hasDisambig
                ? (() => { const d = disambig[disambigIndex]; return d.auto_assigned ? `I picked ${d.current_brand} for ${d.product_category}` : d.current_brand ? `${d.product_category} (${d.current_brand}) — which brand?` : `${d.product_category} — which brand?` })()
                : pennyText}
              {!hasDisambig && pennyTyping && <span className="cursor-blink" style={{ fontWeight: 300, marginLeft: '1px' }}>|</span>}
            </span>
            {disambig.length > 1 && hasDisambig && keyboardOpen && (
              <span style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', flexShrink: 0 }}>{disambigIndex + 1}/{disambig.length}</span>
            )}
          </div>
          {/* Screen reader gets full text after typing completes */}
          {!hasDisambig && !pennyTyping && pennyText && (
            <span className="sr-only" aria-live="polite">{pennyText}</span>
          )}
          {!hasDisambig && !keyboardOpen && !pennyTyping && buttons.length > 0 && (
            <div style={{ display: 'flex', gap: '8px', marginTop: '8px', paddingLeft: indent(18) }}>
              {buttons.map((btn, i) => (
                <button key={i} onClick={btn.onClick} style={actionBtnStyle}><span style={{ ...btnStyle, display: 'inline-block' }}>{btn.label}</span></button>
              ))}
            </div>
          )}
        </div>
        )}
        {hasDisambig && (() => {
          const d = disambig[disambigIndex]
          const isAuto = d.auto_assigned && !showAltsForAuto
          const pad = keyboardOpen ? '4px 10px' : '5px 12px'
          return (
            <div style={{ position: 'relative' }}>
              <div style={{ display: 'flex', flexWrap: 'nowrap', overflowX: 'auto', gap: '6px', padding: keyboardOpen ? `0 12px 2px ${indent(18)}px` : `0 16px 4px ${indent(28)}px`, WebkitOverflowScrolling: 'touch' as any, scrollbarWidth: 'none' as any, msOverflowStyle: 'none' as any }}>
                {isAuto ? (
                  <>
                    <Chip onClick={() => { setShowAltsForAuto(false); onBrandPick(d.current_brand) }} pad={pad}>OK</Chip>
                    <Chip onClick={() => setShowAltsForAuto(true)} pad={pad} pill={quietPill}>Change</Chip>
                    {disambig.length > 1 && (
                      <span style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', alignSelf: 'center', paddingLeft: '4px', flexShrink: 0 }}>{disambigIndex + 1}/{disambig.length}</span>
                    )}
                  </>
                ) : (
                  <>
                    {d.current_brand && !d.alternatives.includes(d.current_brand) && (
                      <Chip onClick={() => { setShowAltsForAuto(false); onBrandPick(d.current_brand) }} pad={pad} pill={{ boxShadow: '0 0 0 2px var(--brand)' }}>{d.current_brand}</Chip>
                    )}
                    {d.alternatives.filter(a => a !== '').map((alt, i) => (
                      <Chip key={i} onClick={() => { setShowAltsForAuto(false); onBrandPick(alt) }} pad={pad}
                        pill={alt === d.current_brand ? { boxShadow: '0 0 0 2px var(--brand)' } : quietPill}>{alt}</Chip>
                    ))}
                    <Chip onClick={() => { setShowAltsForAuto(false); onSkipDisambig() }} ariaLabel="Skip brand selection" pad={pad}
                      pill={{ ...quietPill, color: 'var(--text-secondary)' }}>Skip</Chip>
                    {disambig.length > 1 && !keyboardOpen && (
                      <span style={{ fontFamily: FONT, fontSize: '0.8125rem', color: 'var(--text-secondary)', alignSelf: 'center', paddingLeft: '4px', flexShrink: 0 }}>{disambigIndex + 1}/{disambig.length}</span>
                    )}
                  </>
                )}
              </div>
              <div style={{ position: 'absolute', right: 0, top: 0, bottom: 0, width: '28px', background: `linear-gradient(to right, transparent, ${bgColor})`, pointerEvents: 'none' }} />
            </div>
          )
        })()}
      </div>

      {/* Photo thumbnail strip */}
      {pendingImages.length > 0 && (
        <div style={{ display: 'flex', gap: '8px', padding: '8px 12px', overflowX: 'auto', WebkitOverflowScrolling: 'touch', backgroundColor: 'var(--surface)', borderTop: '1px solid var(--border)', flexShrink: 0 }}>
          {pendingImages.map((img, idx) => (
            <div key={idx} style={{ position: 'relative', flexShrink: 0 }}>
              <img src={img} alt={`Preview ${idx + 1}`} style={{ width: '56px', height: '56px', borderRadius: '8px', objectFit: 'cover' }} />
              <button
                aria-label={`Remove image ${idx + 1}`}
                onClick={() => onRemoveImage(idx)}
                style={{
                  position: 'absolute', top: '-4px', right: '-4px',
                  width: '44px', height: '44px', background: 'transparent', border: 'none',
                  display: 'flex', alignItems: 'center', justifyContent: 'center',
                  cursor: 'pointer', padding: 0,
                }}
              ><span aria-hidden="true" style={{
                width: '22px', height: '22px', borderRadius: '50%',
                backgroundColor: 'var(--text)', color: '#fff',
                fontSize: FONT_2XS, lineHeight: '22px', textAlign: 'center',
              }}>×</span></button>
            </div>
          ))}
        </div>
      )}

      {/* Chat input bar */}
      <div style={chatBarStyle}>
        <div style={{ display: 'flex', alignItems: 'flex-end', gap: '4px' }}>
          <button
            title="Take photo"
            aria-label="Take photo with camera"
            onClick={() => onOpenCamera()}
            style={{ ...btnUtils.icon, flexShrink: 0, width: '44px', height: '44px', minWidth: 'auto', minHeight: 'auto' }}
          >
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"/>
              <circle cx="12" cy="13" r="4"/>
            </svg>
          </button>
          <button
            title="Add from photo library"
            aria-label="Add from photo library"
            onClick={() => onAddPhoto()}
            style={{ ...btnUtils.icon, flexShrink: 0, width: '44px', height: '44px', minWidth: 'auto', minHeight: 'auto' }}
          >
            <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="var(--brand)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <rect x="3" y="3" width="18" height="18" rx="2" ry="2"/>
              <circle cx="8.5" cy="8.5" r="1.5"/>
              <polyline points="21 15 16 10 5 21"/>
            </svg>
          </button>
          <div style={chatPillStyle}>
            <textarea
              ref={chatInputRef as React.RefObject<HTMLTextAreaElement>}
              rows={1}
              enterKeyHint="send"
              aria-label={hasDisambig ? "Type a brand name" : "Add items or tell Penny anything"}
              placeholder={hasDisambig ? "Or type a brand name\u2026" : (customPlaceholder || "Add, edit, or ask Penny\u2026")}
              value={chatText}
              onChange={e => {
                onChatTextChange(e.target.value)
                e.target.style.height = 'auto'
                e.target.style.height = Math.min(e.target.scrollHeight, 120) + 'px'
              }}
              onKeyDown={e => {
                if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); clearAutoSubmit(); onSend() }
              }}
              onPaste={onPaste}
              disabled={chatLoading}
              style={{ ...chatInputStyle, resize: 'none' as const, overflowY: 'hidden' as const, maxHeight: '120px' }}
            />
            <button
              onClick={() => { clearAutoSubmit(); onSend() }}
              disabled={!canSend}
              aria-label="Send message"
              style={{ ...chatSendStyle(canSend), position: 'relative' }}
            >
              {/* Circular progress ring for auto-submit countdown */}
              {autoSubmitProgress && (
                <svg
                  width="36" height="36"
                  viewBox="0 0 36 36"
                  style={{ position: 'absolute', top: '4px', left: '4px', pointerEvents: 'none' }}
                >
                  <circle
                    cx="18" cy="18" r="15"
                    fill="none"
                    stroke="var(--brand)"
                    strokeWidth="2.5"
                    strokeDasharray={RING_CIRCUMFERENCE}
                    strokeDashoffset={RING_CIRCUMFERENCE}
                    strokeLinecap="round"
                    style={{
                      animation: `pennyAutoSubmitRing ${AUTO_SUBMIT_DELAY}ms linear forwards`,
                      transformOrigin: 'center',
                      transform: 'rotate(-90deg)',
                      opacity: 0.5,
                    }}
                  />
                </svg>
              )}
              {chatLoading
                ? <span style={{ fontSize: FONT_2XS, fontFamily: FONT }}>…</span>
                : <svg width="18" height="18" viewBox="0 0 20 20" fill="none">
                    <path d="M18 2L9 11M18 2l-6 16-3-7-7-3 16-6z" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"/>
                  </svg>
              }
            </button>
          </div>
        </div>
      </div>
    </>
  )
}
