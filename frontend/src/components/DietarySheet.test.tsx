import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { DietarySheet } from './DietarySheet'

vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
import { fetchAction, fetchAPI } from '../api'

function renderSheet(prefs: unknown = { allergens: [], diets: [], avoid_brands: [] }) {
  vi.mocked(fetchAPI).mockResolvedValue(prefs as Record<string, unknown> | null)
  const props = { open: true, onClose: vi.fn(), onSaved: vi.fn(), onFailed: vi.fn() }
  render(<DietarySheet {...props} />)
  return props
}

const chip = (name: string) => screen.getByRole('button', { name })
const save = () => screen.getByRole('button', { name: 'Save' })
const patchBody = () => JSON.parse(vi.mocked(fetchAction).mock.calls[0][1]!.body as string)

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
})

describe('DietarySheet', () => {
  it('shows the title, the line, both sections, the field, Save and Cancel', async () => {
    renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalledWith('/api/preferences'))
    expect(screen.getByText('Allergies and diets')).toBeTruthy()
    expect(screen.getByText('Penny keeps these out of your swaps and suggestions.')).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Allergies' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Diets' })).toBeTruthy()
    for (const c of ['Peanuts', 'Tree nuts', 'Milk', 'Eggs', 'Gluten', 'Soy', 'Fish', 'Shellfish', 'Sesame', 'Vegetarian', 'Vegan', 'Halal', 'Kosher']) {
      expect(chip(c).getAttribute('aria-pressed')).toBe('false')
    }
    const field = screen.getByLabelText('Anything else to avoid?') as HTMLInputElement
    expect(field.placeholder).toBe('Like mustard or corn')
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeTruthy()
  })

  it('keeps Save disabled until something changes', async () => {
    renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    expect((save() as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(chip('Peanuts'))
    expect((save() as HTMLButtonElement).disabled).toBe(false)
    fireEvent.click(chip('Peanuts'))
    expect((save() as HTMLButtonElement).disabled).toBe(true)
  })

  it('two taps: a chip and Save send one PATCH with allergens and diets, not avoid_brands', async () => {
    const props = renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(chip('Peanuts'))
    fireEvent.click(chip('Vegan'))
    expect(chip('Peanuts').getAttribute('aria-pressed')).toBe('true')
    fireEvent.click(save())
    await waitFor(() => expect(props.onSaved).toHaveBeenCalledTimes(1))
    expect(fetchAction).toHaveBeenCalledTimes(1)
    const [url, init] = vi.mocked(fetchAction).mock.calls[0]
    expect(url).toBe('/api/preferences')
    expect(init!.method).toBe('PATCH')
    expect(patchBody()).toEqual({ allergens: ['peanut'], diets: ['vegan'] })
  })

  it('sends free text as typed, split on commas, as allergens', async () => {
    renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.change(screen.getByLabelText('Anything else to avoid?'), { target: { value: 'Mustard, corn' } })
    fireEvent.click(save())
    await waitFor(() => expect(fetchAction).toHaveBeenCalled())
    expect(patchBody()).toEqual({ allergens: ['Mustard', ' corn'] })
  })

  it('pre-fills from GET: chips selected, other allergens in the field, other diets kept', async () => {
    renderSheet({ allergens: ['peanut', 'mustard'], diets: ['vegan', 'keto'], avoid_brands: [] })
    await waitFor(() => expect(chip('Peanuts').getAttribute('aria-pressed')).toBe('true'))
    expect(chip('Vegan').getAttribute('aria-pressed')).toBe('true')
    expect((screen.getByLabelText('Anything else to avoid?') as HTMLInputElement).value).toBe('mustard')
    fireEvent.click(chip('Halal'))
    fireEvent.click(save())
    await waitFor(() => expect(fetchAction).toHaveBeenCalled())
    expect(patchBody()).toEqual({ diets: ['vegan', 'halal', 'keto'] })
  })

  it('matches stored values in any case, so un-toggling a "Vegan" chip removes it', async () => {
    renderSheet({ allergens: ['Peanut'], diets: ['Vegan'], avoid_brands: [] })
    await waitFor(() => expect(chip('Vegan').getAttribute('aria-pressed')).toBe('true'))
    expect(chip('Peanuts').getAttribute('aria-pressed')).toBe('true')
    expect((screen.getByLabelText('Anything else to avoid?') as HTMLInputElement).value).toBe('')
    fireEvent.click(chip('Vegan'))
    fireEvent.click(save())
    await waitFor(() => expect(fetchAction).toHaveBeenCalled())
    expect(patchBody()).toEqual({ diets: [] })
  })

  it('a failed save calls onFailed and keeps the choices', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500 })
    const props = renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(chip('Gluten'))
    fireEvent.click(save())
    await waitFor(() => expect(props.onFailed).toHaveBeenCalledTimes(1))
    expect(props.onSaved).not.toHaveBeenCalled()
    expect(chip('Gluten').getAttribute('aria-pressed')).toBe('true')
    expect((save() as HTMLButtonElement).disabled).toBe(false)
  })

  it('a failed load (GET answered 500, so fetchAPI gives null) calls onFailed and keeps Save disabled', async () => {
    const props = renderSheet(null)
    await waitFor(() => expect(props.onFailed).toHaveBeenCalledTimes(1))
    fireEvent.click(chip('Soy'))
    expect((save() as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(save())
    expect(fetchAction).not.toHaveBeenCalled()
  })

  it('Cancel closes without saving', async () => {
    const props = renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    fireEvent.click(chip('Fish'))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(props.onClose).toHaveBeenCalledTimes(1)
    expect(fetchAction).not.toHaveBeenCalled()
  })

  // Release review #3: a stale sheet must not erase an allergy saved elsewhere.
  it('sends only the changed field and the revision GET returned', async () => {
    renderSheet({ allergens: ['peanut'], diets: [], avoid_brands: [], revision: 4 })
    await waitFor(() => expect(chip('Peanuts').getAttribute('aria-pressed')).toBe('true'))
    fireEvent.click(chip('Vegan'))
    fireEvent.click(save())
    await waitFor(() => expect(fetchAction).toHaveBeenCalled())
    expect(patchBody()).toEqual({ diets: ['vegan'], revision: 4 })
  })

  it('a 409 says the settings changed elsewhere and reloads them, without onSaved or onFailed', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 409 })
    const props = renderSheet({ allergens: [], diets: [], avoid_brands: [], revision: 1 })
    await waitFor(() => expect(fetchAPI).toHaveBeenCalledTimes(1))
    await waitFor(() => expect((save() as HTMLButtonElement).disabled).toBe(true))
    // Another device saved peanuts meanwhile.
    vi.mocked(fetchAPI).mockResolvedValue({ allergens: ['peanut'], diets: [], avoid_brands: [], revision: 2 })
    fireEvent.click(chip('Vegan'))
    fireEvent.click(save())
    await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Your dietary settings changed on another device. Check them and save again.'))
    await waitFor(() => expect(chip('Peanuts').getAttribute('aria-pressed')).toBe('true'))
    expect(fetchAPI).toHaveBeenCalledTimes(2)
    expect(chip('Vegan').getAttribute('aria-pressed')).toBe('false')
    expect(props.onSaved).not.toHaveBeenCalled()
    expect(props.onFailed).not.toHaveBeenCalled()
  })

  it('uses no forbidden vocabulary in its copy', async () => {
    renderSheet()
    await waitFor(() => expect(fetchAPI).toHaveBeenCalled())
    const textContent = document.body.textContent || ''
    for (const w of [/\bAI\b/, /\bbot\b/i, /\bassistant\b/i, /\bfamily\b/i]) {
      expect(textContent).not.toMatch(w)
    }
  })
})
