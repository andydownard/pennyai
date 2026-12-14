// Penny's settings as the shopper meets them: the three switches and the
// convenience/savings slider on the real settings hook, wired the way App.tsx
// wires them, with only the network stubbed. What this protects:
//   - each switch shows what the server saved, and a tap on the switch, on its
//     row, or Enter/Space sends one PATCH carrying only its own setting;
//   - "Show sponsored deals" goes back and says so when the save fails, and the
//     next tap asks the server again;
//   - the slider moves at once, saves once after a 400 ms pause, still saves if
//     the shopper leaves first, and its caption changes where the server's rule
//     does (33 and 67, swap_eligibility.go).
// The hook's own rollback rules for the other two switches are in
// useSettingsState.rollback.test.tsx and are not repeated here.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, act } from '@testing-library/react'

vi.mock('../analytics', () => ({ track: vi.fn() }))

import { PennySettings } from './PennySettingsScreen'
import { useSettingsState } from '../hooks/useSettingsState'
import { setSessionExpiredHandler } from '../api'

const TOAST = 'Something went wrong. Try again.'
const toast = vi.fn()

/** PennySettings on the real settings hook, as App.tsx's Settings screen wires it. */
function Settings() {
  const s = useSettingsState({ screen: 'settings', currentUserId: 'u1', showToast: toast })
  return (
    <PennySettings
      pennySlider={s.pennySlider} pennyAutotune={s.pennyAutotune} storeOrderEnabled={s.storeOrderEnabled}
      pennyDeals={s.pennyDeals} onDealsToggle={s.toggleDeals} onSliderChange={s.setPennySlider}
      onAutotuneToggle={s.toggleAutotune} onStoreOrderToggle={s.toggleStoreOrder}
      track={vi.fn()} showToast={toast}
    />
  )
}

type Answer = { status: number; body?: unknown } | 'offline'
const SAVED_OK: Answer = { status: 200, body: { success: true } }
const REFUSED: Answer = { status: 500, body: { error: 'Failed to update settings' } }

let saved: Record<string, unknown> // what GET /api/settings answers
let patchAnswer: Answer // what PATCH /api/settings answers
let fetchMock: ReturnType<typeof vi.fn>

function reply(status: number, body: unknown = {}): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

beforeEach(() => {
  vi.useFakeTimers()
  toast.mockClear()
  saved = { penny_slider: 35, penny_autotune: true, store_order_enabled: true, penny_deals: true }
  patchAnswer = SAVED_OK
  fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method !== 'PATCH') return reply(200, saved)
    if (patchAnswer === 'offline') throw new TypeError('Failed to fetch')
    return reply(patchAnswer.status, patchAnswer.body)
  })
  vi.stubGlobal('fetch', fetchMock)
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  setSessionExpiredHandler(() => {})
})

/** Lets time pass, pending requests answer and React re-render. */
const wait = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

/** Opens Settings with the server holding these values, and waits for them to load. */
async function open(server: Record<string, unknown> = {}) {
  Object.assign(saved, server)
  const view = render(<Settings />)
  await wait()
  return view
}

/** The bodies of the PATCH /api/settings requests sent so far, in order. */
const patches = () => fetchMock.mock.calls
  .filter(([url, init]) => url === '/api/settings' && (init as RequestInit | undefined)?.method === 'PATCH')
  .map(([, init]) => JSON.parse((init as RequestInit).body as string))

const SWITCHES = [
  { label: 'Learn from my choices', row: 'Toggle learn from my choices', field: 'penny_autotune' },
  { label: 'Reorder list by how I shop', row: 'Toggle reorder list by how I shop', field: 'store_order_enabled' },
  { label: 'Show sponsored deals', row: 'Toggle show sponsored deals', field: 'penny_deals' },
]
const DEALS = 'Show sponsored deals'
const isOn = (label: string) => screen.getByRole('switch', { name: label }).getAttribute('aria-checked') === 'true'

describe.each(SWITCHES)('the "$label" switch', ({ label, row, field }) => {
  it('is off when the server has it off, while the other two stay on', async () => {
    await open({ [field]: false })
    for (const s of SWITCHES) expect(isOn(s.label)).toBe(s.label !== label)
  })

  it('a tap on the switch flips it at once and sends one PATCH carrying only its own setting', async () => {
    await open()
    fireEvent.click(screen.getByRole('switch', { name: label }))
    expect(isOn(label)).toBe(false) // before the server has answered
    await wait()
    expect(patches()).toEqual([{ [field]: false }])
    expect(isOn(label)).toBe(false)
    expect(toast).not.toHaveBeenCalled()
  })

  it('a tap anywhere on its row turns it on, once', async () => {
    await open({ [field]: false })
    fireEvent.click(screen.getByRole('button', { name: row }))
    expect(isOn(label)).toBe(true)
    await wait()
    expect(patches()).toEqual([{ [field]: true }])
  })

  it('Enter or Space on its row toggles it, and other keys do not', async () => {
    await open()
    const rowEl = screen.getByRole('button', { name: row })
    fireEvent.keyDown(rowEl, { key: 'Tab' })
    fireEvent.keyDown(rowEl, { key: 'a' })
    expect(isOn(label)).toBe(true)
    fireEvent.keyDown(rowEl, { key: 'Enter' })
    expect(isOn(label)).toBe(false)
    // Space is taken by the switch, so it does not also scroll the page.
    expect(fireEvent.keyDown(rowEl, { key: ' ' })).toBe(false)
    expect(isOn(label)).toBe(true)
    await wait()
    expect(patches()).toEqual([{ [field]: false }, { [field]: true }])
  })
})

describe('"Show sponsored deals" when the save does not go through', () => {
  it.each([
    ['the server refuses it', REFUSED],
    ['the server cannot be reached', 'offline' as Answer],
  ])('%s: the switch goes back to what is saved and the shopper is told once', async (_why, answer) => {
    patchAnswer = answer
    await open()
    fireEvent.click(screen.getByRole('switch', { name: DEALS }))
    expect(isOn(DEALS)).toBe(false)
    await wait()
    expect(isOn(DEALS)).toBe(true)
    expect(toast).toHaveBeenCalledTimes(1)
    expect(toast).toHaveBeenCalledWith(TOAST, 'error')
  })

  it('an expired session is left to the sign-in handler, with no message from settings on top', async () => {
    const expired = vi.fn()
    setSessionExpiredHandler(expired)
    patchAnswer = { status: 401 }
    await open()
    fireEvent.click(screen.getByRole('switch', { name: DEALS }))
    await wait()
    expect(expired).toHaveBeenCalledTimes(1)
    expect(toast).not.toHaveBeenCalled()
  })

  it('the next tap after a refusal asks the server again for the same change, and it sticks', async () => {
    patchAnswer = REFUSED
    await open()
    fireEvent.click(screen.getByRole('switch', { name: DEALS }))
    await wait()
    patchAnswer = SAVED_OK
    fireEvent.click(screen.getByRole('switch', { name: DEALS }))
    await wait()
    expect(isOn(DEALS)).toBe(false)
    expect(patches()).toEqual([{ penny_deals: false }, { penny_deals: false }])
    expect(toast).toHaveBeenCalledTimes(1)
  })
})

describe('the convenience and savings slider', () => {
  const slider = () => screen.getByRole('slider', { name: 'Convenience versus savings preference' }) as HTMLInputElement
  const move = (to: number) => fireEvent.change(slider(), { target: { value: String(to) } })
  // The slider is in reach only while "Learn from my choices" is off.
  const openWithSlider = (server: Record<string, unknown> = {}) => open({ penny_autotune: false, ...server })

  it('moves at once and saves once the shopper has paused for 400 ms', async () => {
    await openWithSlider()
    move(80)
    expect(slider().value).toBe('80')
    await wait(399)
    expect(patches()).toEqual([])
    await wait(1)
    expect(patches()).toEqual([{ penny_slider: 80 }])
    expect(toast).not.toHaveBeenCalled()
  })

  it('a drag through several positions saves only the last one', async () => {
    await openWithSlider()
    move(50)
    await wait(300)
    move(60)
    await wait(300)
    move(70)
    await wait(399)
    expect(patches()).toEqual([])
    await wait(1)
    expect(patches()).toEqual([{ penny_slider: 70 }])
  })

  // Regression: the slider saved through fetchAPI, which answers null for every
  // failure, and only wrote to the console, so a failed save looked saved.
  it.each([
    ['the server refuses it', REFUSED],
    ['the server cannot be reached', 'offline' as Answer],
  ])('a save that fails (%s) tells the shopper once', async (_why, answer) => {
    patchAnswer = answer
    await openWithSlider()
    move(80)
    await wait(400)
    expect(patches()).toEqual([{ penny_slider: 80 }])
    expect(toast).toHaveBeenCalledTimes(1)
    expect(toast).toHaveBeenCalledWith(TOAST, 'error')
    // Owner decision 2026-12-13: the slider goes back to the value that was saved.
    expect(slider().value).toBe('35')
  })

  it('an expired session during a save is left to the sign-in handler, with no message from settings on top', async () => {
    const expired = vi.fn()
    setSessionExpiredHandler(expired)
    patchAnswer = { status: 401 }
    await openWithSlider()
    move(80)
    await wait(400)
    expect(expired).toHaveBeenCalledTimes(1)
    expect(toast).not.toHaveBeenCalled()
  })

  it('leaving Settings before the pause ends still saves the last position', async () => {
    const view = await openWithSlider()
    move(80)
    await wait(100)
    view.unmount()
    await wait(300)
    expect(patches()).toEqual([{ penny_slider: 80 }])
  })

  it.each([
    [33, 'Penny sticks to your usual picks'],
    [34, 'Penny suggests a mix of favorites and new finds'],
    [66, 'Penny suggests a mix of favorites and new finds'],
    [67, 'Penny loves trying new brands and products'],
  ])('at %i the caption reads "%s"', async (position, caption) => {
    await openWithSlider({ penny_slider: position })
    expect(screen.getByText(caption)).toBeInTheDocument()
  })
})
