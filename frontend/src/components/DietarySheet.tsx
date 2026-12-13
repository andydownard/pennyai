import { useEffect, useState } from 'react'
import { ActionSheet } from './ActionSheet'
import { fetchAPI, fetchAction } from '../api'
import { ALLERGEN_CHOICES, DIET_CHOICES } from '../dietaryChoices'
import type { DietaryChoice } from '../dietaryChoices'
import { FONT, FONT_BASE, FONT_MD, FONT_SM, FONT_XS, listStyles } from '../styles'

interface DietarySheetProps {
  open: boolean
  onClose: () => void
  /** The PATCH succeeded. The sheet does not close itself. */
  onSaved: () => void
  /** The load or the save failed. The sheet stays open with the choices kept. */
  onFailed: () => void
}

interface Prefs { allergens?: string[]; diets?: string[]; revision?: number }

const CONFLICT_MESSAGE = 'Your dietary settings changed on another device. Check them and save again.'

const allergenValues = new Set(ALLERGEN_CHOICES.map(c => c.value))
const dietValues = new Set(DIET_CHOICES.map(c => c.value))

// One string per field, to tell which fields changed since the load.
const allergenSignature = (allergens: Set<string>, other: string) => JSON.stringify([[...allergens].sort(), other])
const dietSignature = (diets: Set<string>) => JSON.stringify([...diets].sort())

/**
 * "Allergies and diets": chips for the common allergens and diets plus a free
 * text field (comma separated, stored as allergens). Opened by Penny's
 * onboarding question and by the row in Penny settings. Pre-filled from
 * GET /api/preferences; Save sends one PATCH with only the fields that
 * changed (allergens, diets) and the revision GET returned, so a sheet left
 * open elsewhere cannot erase them. The server answers 409 when the profile
 * changed since the load; the sheet then reloads and says so. The server
 * cleans the entries.
 */
export function DietarySheet({ open, onClose, onSaved, onFailed }: DietarySheetProps) {
  const [allergens, setAllergens] = useState<Set<string>>(new Set())
  const [diets, setDiets] = useState<Set<string>>(new Set())
  const [other, setOther] = useState('')
  // Diets the server holds that have no chip: sent back unchanged.
  const [otherDiets, setOtherDiets] = useState<string[]>([])
  const [initial, setInitial] = useState<{ allergens: string; diets: string } | null>(null)
  const [revision, setRevision] = useState<number | undefined>(undefined)
  const [saving, setSaving] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [loads, setLoads] = useState(0)

  useEffect(() => {
    if (!open) { setConflict(false); return }
    let live = true
    setInitial(null)
    fetchAPI<Prefs>('/api/preferences').then(prefs => {
      if (!live) return
      if (!prefs) { onFailed(); return }
      // Rows saved before the server lowercased entries may hold "Vegan".
      const a = (prefs.allergens || []).map(v => v.toLowerCase())
      const d = (prefs.diets || []).map(v => v.toLowerCase())
      const chipA = new Set(a.filter(v => allergenValues.has(v)))
      const chipD = new Set(d.filter(v => dietValues.has(v)))
      const text = a.filter(v => !allergenValues.has(v)).join(', ')
      setAllergens(chipA)
      setDiets(chipD)
      setOther(text)
      setOtherDiets(d.filter(v => !dietValues.has(v)))
      setRevision(typeof prefs.revision === 'number' ? prefs.revision : undefined)
      setInitial({ allergens: allergenSignature(chipA, text), diets: dietSignature(chipD) })
    })
    return () => { live = false }
  }, [open, loads]) // eslint-disable-line react-hooks/exhaustive-deps

  const toggle = (set: Set<string>, setter: (s: Set<string>) => void, value: string) => {
    const next = new Set(set)
    if (next.has(value)) next.delete(value)
    else next.add(value)
    setter(next)
  }

  const allergensChanged = initial !== null && allergenSignature(allergens, other) !== initial.allergens
  const dietsChanged = initial !== null && dietSignature(diets) !== initial.diets
  const changed = allergensChanged || dietsChanged

  const save = async () => {
    if (!changed || saving) return
    setSaving(true)
    const typed = other.trim() ? other.split(',') : []
    const res = await fetchAction('/api/preferences', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        ...(allergensChanged && { allergens: [...ALLERGEN_CHOICES.map(c => c.value).filter(v => allergens.has(v)), ...typed] }),
        ...(dietsChanged && { diets: [...DIET_CHOICES.map(c => c.value).filter(v => diets.has(v)), ...otherDiets] }),
        ...(revision !== undefined && { revision }),
      }),
    })
    setSaving(false)
    if (res.ok) { setConflict(false); onSaved() }
    else if (res.status === 409) { setConflict(true); setLoads(n => n + 1) }
    else if (res.status !== 401) onFailed()
  }

  const chips = (choices: DietaryChoice[], selected: Set<string>, setter: (s: Set<string>) => void) => (
    <div style={{ display: 'flex', flexWrap: 'wrap', gap: '8px', justifyContent: 'flex-start' }}>
      {choices.map(c => {
        const on = selected.has(c.value)
        return (
          <button
            key={c.value}
            type="button"
            aria-pressed={on}
            data-testid="dietary-chip"
            onClick={() => toggle(selected, setter, c.value)}
            style={{
              minHeight: '44px', minWidth: '44px', padding: '10px 14px',
              borderRadius: '22px', cursor: 'pointer',
              border: `1.5px solid ${on ? 'var(--brand)' : 'var(--border)'}`,
              backgroundColor: on ? 'var(--brand)' : 'var(--surface)',
              color: on ? '#FFFFFF' : 'var(--text)',
              fontFamily: FONT, fontSize: FONT_SM, fontWeight: 500,
              display: 'inline-flex', alignItems: 'center', gap: '6px',
            }}
          >
            {on && <span aria-hidden="true">{'✓'}</span>}
            {c.label}
          </button>
        )
      })}
    </div>
  )

  const sectionTitle = (label: string) => (
    <div role="heading" aria-level={3} style={{ fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, color: 'var(--text)', margin: '16px 0 8px' }}>{label}</div>
  )

  return (
    <ActionSheet isOpen={open} onClose={onClose} title="Allergies and diets">
      <div data-testid="dietary-sheet" style={{ display: 'flex', flexDirection: 'column' }}>
        <p style={{ fontFamily: FONT, fontSize: FONT_XS, color: 'var(--text-secondary)', margin: '-8px 0 0', textAlign: 'center' }}>
          Penny keeps these out of your swaps and suggestions.
        </p>
        {conflict && (
          <p role="alert" style={{ fontFamily: FONT, fontSize: FONT_SM, color: 'var(--text)', margin: '12px 0 0', textAlign: 'center' }}>
            {CONFLICT_MESSAGE}
          </p>
        )}
        {sectionTitle('Allergies')}
        {chips(ALLERGEN_CHOICES, allergens, setAllergens)}
        {sectionTitle('Diets')}
        {chips(DIET_CHOICES, diets, setDiets)}
        <label htmlFor="dietary-other" style={{ fontFamily: FONT, fontSize: FONT_SM, fontWeight: 600, color: 'var(--text)', margin: '16px 0 8px' }}>
          Anything else to avoid?
        </label>
        <input
          id="dietary-other"
          type="text"
          value={other}
          onChange={e => setOther(e.target.value)}
          placeholder="Like mustard or corn"
          style={{
            minHeight: '44px', padding: '10px 12px', boxSizing: 'border-box', width: '100%',
            border: '1px solid var(--border)', borderRadius: '10px',
            backgroundColor: 'var(--surface)', color: 'var(--text)',
            fontFamily: FONT, fontSize: FONT_MD,
          }}
        />
        <button
          type="button"
          onClick={save}
          disabled={!changed || saving}
          style={{ ...listStyles.sheetButton, minHeight: '44px', marginTop: '20px', opacity: changed && !saving ? 1 : 0.4, cursor: changed && !saving ? 'pointer' : 'default' }}
        >Save</button>
        <button
          type="button"
          onClick={onClose}
          style={{
            background: 'none', border: 'none', cursor: 'pointer', minHeight: '44px',
            fontFamily: FONT, fontSize: FONT_BASE, color: 'var(--text-secondary)',
            padding: '4px 0', textAlign: 'center', width: '100%', marginTop: '4px',
          }}
        >Cancel</button>
      </div>
    </ActionSheet>
  )
}
