import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { PennySettings } from './PennySettingsScreen'

vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
import { fetchAction, fetchAPI } from '../api'

function renderSettings() {
  const props = {
    pennySlider: 35, pennyAutotune: false, storeOrderEnabled: true,
    onSliderChange: vi.fn(), onAutotuneToggle: vi.fn(), onStoreOrderToggle: vi.fn(),
    track: vi.fn(), showToast: vi.fn(),
  }
  render(<PennySettings {...props} />)
  return props
}

const row = () => screen.getByRole('button', { name: /Allergies and diets/ })

describe('PennySettings: Show sponsored deals row', () => {
  it('shows the switch and reports a tap', () => {
    const onDealsToggle = vi.fn()
    render(<PennySettings pennySlider={35} pennyAutotune={false} storeOrderEnabled pennyDeals={false}
      onSliderChange={vi.fn()} onAutotuneToggle={vi.fn()} onStoreOrderToggle={vi.fn()} onDealsToggle={onDealsToggle}
      track={vi.fn()} />)
    expect(screen.getByText('Show sponsored deals')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Toggle show sponsored deals' }))
    expect(onDealsToggle).toHaveBeenCalled()
  })
})

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchAPI).mockResolvedValue({ allergens: ['peanut'], diets: ['vegan'], avoid_brands: [] })
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
})

describe('PennySettings: Allergies and diets row', () => {
  it('shows the row with its subtitle and loads nothing until tapped', () => {
    renderSettings()
    expect(row()).toBeTruthy()
    expect(screen.getByText('Penny keeps these out of your swaps')).toBeTruthy()
    expect(fetchAPI).not.toHaveBeenCalled()
  })

  it('opens the sheet pre-filled from GET /api/preferences', async () => {
    renderSettings()
    fireEvent.click(row())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Peanuts' }).getAttribute('aria-pressed')).toBe('true'))
    expect(fetchAPI).toHaveBeenCalledWith('/api/preferences')
    expect(screen.getByRole('button', { name: 'Vegan' }).getAttribute('aria-pressed')).toBe('true')
  })

  it('a failed save shows the error toast and keeps the sheet open', async () => {
    vi.mocked(fetchAction).mockResolvedValue({ ok: false, status: 500 })
    const props = renderSettings()
    fireEvent.click(row())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Peanuts' }).getAttribute('aria-pressed')).toBe('true'))
    fireEvent.click(screen.getByRole('button', { name: 'Soy' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith('Something went wrong. Try again.', 'error'))
    expect(screen.getByTestId('dietary-sheet')).toBeTruthy()
  })

  it('a successful save confirms and closes the sheet', async () => {
    const props = renderSettings()
    fireEvent.click(row())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Peanuts' }).getAttribute('aria-pressed')).toBe('true'))
    fireEvent.click(screen.getByRole('button', { name: 'Soy' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(props.showToast).toHaveBeenCalledWith("Got it. I'll remember that."))
    await waitFor(() => expect(screen.queryByTestId('dietary-sheet')).toBeNull())
  })
})

// The switch itself is tested in HouseholdNudges.test.tsx; here, only that
// settings shows it, off, where the browser has web push.
describe('PennySettings: Household nudges row', () => {
  it('shows the switch, off, in a browser with web push', async () => {
    vi.mocked(fetchAPI).mockResolvedValue({ public_key: 'BEl6', on: false })
    Object.defineProperty(navigator, 'serviceWorker', {
      configurable: true,
      value: { getRegistration: () => Promise.resolve({ pushManager: { getSubscription: () => Promise.resolve(null) } }) },
    })
    Object.assign(window, { PushManager: function PushManager() {}, Notification: { permission: 'default' } })
    try {
      renderSettings()
      const nudges = await screen.findByRole('switch', { name: 'Household nudges' })
      expect(nudges.getAttribute('aria-checked')).toBe('false')
      expect(fetchAPI).toHaveBeenCalledWith('/api/household/nudges')
    } finally {
      Reflect.deleteProperty(navigator, 'serviceWorker')
      Reflect.deleteProperty(window, 'PushManager')
      Reflect.deleteProperty(window, 'Notification')
    }
  })
})
