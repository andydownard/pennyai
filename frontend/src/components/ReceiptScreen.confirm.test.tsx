// Receipt review: Penny's unsure matches start undecided.
//
// The card says "I'm not sure about" these lines, so it must not answer for the
// household. One tap on the submit button used to confirm every unsure line at
// once; the server then treats each confirmed line as a verified purchase and
// feeds the shared abbreviation dictionary. Now nothing is decided on open, only
// the lines a person answered are sent, and the tap targets are big enough for
// one hand (44px, 16px apart; DESIGN_SPEC.md "Touch Targets").

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, fireEvent, act } from '@testing-library/react'

vi.mock('../api', () => ({ fetchAPI: vi.fn() }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI } from '../api'
import { ReceiptScreen } from './ReceiptScreen'

// These tests wait on timers and promises in real time. A busy machine (other suites running)
// can stretch a one-second test past vitest's default 5s, so allow more.
vi.setConfig({ testTimeout: 20_000 })

const SAVE = 'Save'

const receipt = (over: Record<string, unknown> = {}) => ({
  id: 7, image_hash: 'h', items_found: 9, items_matched: 6, store_name: 'Kroger',
  transaction_date: '2026-10-30', total_cents: 4321, status: 'done', swaps_verified: 0,
  created_at: '2026-10-30T12:00:00Z', ...over,
})

const item = (id: number, over: Record<string, unknown> = {}) => ({
  id, raw_text: `RAW ${id}`, price_cents: 199, quantity: 1, matched_name: `Match ${id}`, confidence: 'high', ...over,
})

const low = (id: number, matched = `Match ${id}`) => item(id, { confidence: 'low', matched_name: matched })

type Handler = (url: string, init?: RequestInit) => unknown

function route(h: Handler) {
  vi.mocked(fetchAPI).mockImplementation(((url: string, init?: RequestInit) => Promise.resolve(h(url, init))) as never)
}

const confirmCalls = () => vi.mocked(fetchAPI).mock.calls.filter(c => String(c[0]).endsWith('/confirm'))
const itemFetches = (receiptId = 7) => vi.mocked(fetchAPI).mock.calls.filter(c => c[0] === `/api/receipts/${receiptId}/items`)
const bodyOf = (call: unknown[]) => JSON.parse((call[1] as RequestInit).body as string)

const yes = (name: string) => screen.getByRole('button', { name: `Confirm ${name}` })
const no = (name: string) => screen.getByRole('button', { name: `Reject ${name}` })
const save = () => screen.getByRole('button', { name: SAVE })

/**
 * Opens the Kroger receipt. `items` is the line list, or a function that answers each
 * request for it (so a test can change what the server says after a save). The confirm
 * endpoint answers {} (a success) unless told otherwise.
 */
async function openKroger(items: unknown, confirm: () => unknown = () => ({})) {
  route(url => {
    if (url === '/api/receipts') return [receipt()]
    if (url.endsWith('/items')) return typeof items === 'function' ? (items as () => unknown)() : items
    if (url.endsWith('/confirm')) return confirm()
    return {}
  })
  render(<ReceiptScreen onSnapReceipt={vi.fn()} />)
  fireEvent.click(await screen.findByRole('button', { name: /Kroger/ }))
  await screen.findByText('RAW 1')
}

const twoUnsure = () => [low(1), low(2, 'Other')]

describe('receipt review: unsure matches start undecided', () => {
  beforeEach(() => { vi.mocked(fetchAPI).mockReset() })

  describe('on open', () => {
    it('decides nothing: the submit button is disabled and dimmed, like the saving state', async () => {
      await openKroger(twoUnsure())
      expect(save()).toBeDisabled()
      expect(save()).toHaveStyle({ opacity: '0.6', cursor: 'default' })
    })

    it('sends nothing when the disabled button is clicked', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(save())
      expect(confirmCalls()).toHaveLength(0)
    })

    it('shows every yes and no unpressed, in the neutral colour', async () => {
      await openKroger(twoUnsure())
      for (const name of ['Match 1', 'Other']) {
        expect(yes(name)).toHaveAttribute('aria-pressed', 'false')
        expect(no(name)).toHaveAttribute('aria-pressed', 'false')
        expect(yes(name)).toHaveStyle({ backgroundColor: 'var(--neutral-bg)' })
        expect(no(name)).toHaveStyle({ backgroundColor: 'var(--neutral-bg)' })
      }
    })
  })

  describe('answering', () => {
    it('presses the chosen button only, and lets her change her mind before saving', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(yes('Match 1'))
      expect(yes('Match 1')).toHaveAttribute('aria-pressed', 'true')
      expect(no('Match 1')).toHaveAttribute('aria-pressed', 'false')
      expect(yes('Other')).toHaveAttribute('aria-pressed', 'false')
      expect(no('Other')).toHaveAttribute('aria-pressed', 'false')
      expect(save()).toBeEnabled()

      fireEvent.click(no('Match 1'))
      expect(yes('Match 1')).toHaveAttribute('aria-pressed', 'false')
      expect(no('Match 1')).toHaveAttribute('aria-pressed', 'true')
    })

    it('a yes on one line sends exactly that one entry, in the request shape the server expects', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(yes('Match 1'))
      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(1))
      const [call] = confirmCalls()
      expect(call[0]).toBe('/api/receipts/7/confirm')
      expect((call[1] as RequestInit).method).toBe('POST')
      expect(bodyOf(call)).toEqual({
        confirmations: [{ line_item_id: 1, confirmed: true, matched_name: 'Match 1' }],
      })
    })

    it('a no on the other line sends that line as not confirmed, and only that line', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(no('Other'))
      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(1))
      expect(bodyOf(confirmCalls()[0])).toEqual({
        confirmations: [{ line_item_id: 2, confirmed: false, matched_name: 'Other' }],
      })
    })

    it('answering both lines sends both, in receipt order, with the server\'s matched_name echoed', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(yes('Other'))
      fireEvent.click(no('Match 1'))
      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(1))
      expect(bodyOf(confirmCalls()[0])).toEqual({
        confirmations: [
          { line_item_id: 1, confirmed: false, matched_name: 'Match 1' },
          { line_item_id: 2, confirmed: true, matched_name: 'Other' },
        ],
      })
    })

    it('a partial answer saves, and the line she left alone still prompts, undecided, after the reload', async () => {
      let lines: unknown[] = twoUnsure()
      // The server promotes the confirmed line, so the reload shows only the other one as unsure.
      await openKroger(() => lines, () => { lines = [item(1), low(2, 'Other')]; return { confirmed: 1 } })
      fireEvent.click(yes('Match 1'))
      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(1))
      expect(bodyOf(confirmCalls()[0]).confirmations).toHaveLength(1)

      expect(await screen.findByText(/I couldn't read one line clearly/)).toBeInTheDocument()
      expect(yes('Other')).toHaveAttribute('aria-pressed', 'false')
      expect(no('Other')).toHaveAttribute('aria-pressed', 'false')
      expect(save()).toBeDisabled()
      expect(itemFetches()).toHaveLength(2)
    })
  })

  describe('leaving the receipt', () => {
    it('going back without answering sends no /confirm request', async () => {
      await openKroger(twoUnsure())
      fireEvent.click(screen.getByRole('button', { name: 'Receipts' }))
      expect(await screen.findByRole('button', { name: 'Snap new receipt' })).toBeInTheDocument()
      expect(confirmCalls()).toHaveLength(0)
    })

    describe('answers from one receipt never reach the next', () => {
      async function openTwoReceipts(bLines: unknown[]) {
        route(url => {
          if (url === '/api/receipts') return [receipt(), receipt({ id: 8, store_name: 'Aldi' })]
          if (url === '/api/receipts/7/items') return twoUnsure()
          if (url === '/api/receipts/8/items') return bLines
          return {}
        })
        render(<ReceiptScreen onSnapReceipt={vi.fn()} />)
        fireEvent.click(await screen.findByRole('button', { name: /Kroger/ }))
        await screen.findByText('RAW 1')
        fireEvent.click(yes('Match 1'))
        fireEvent.click(screen.getByRole('button', { name: 'Receipts' }))
        fireEvent.click(await screen.findByRole('button', { name: /Aldi/ }))
      }

      it('the next receipt opens undecided, even when its lines reuse the same ids', async () => {
        await openTwoReceipts([low(1, 'Bee'), low(2, 'Cee')])
        await screen.findByText(/I couldn't read 2 lines clearly/)
        expect(yes('Bee')).toHaveAttribute('aria-pressed', 'false')
        expect(save()).toBeDisabled()
      })

      it('a later submit carries no line id from the receipt she left', async () => {
        await openTwoReceipts([low(11, 'Bee'), low(12, 'Cee')])
        await screen.findByText(/I couldn't read 2 lines clearly/)
        expect(save()).toBeDisabled()
        fireEvent.click(yes('Bee'))
        fireEvent.click(save())
        await waitFor(() => expect(confirmCalls()).toHaveLength(1))
        expect(confirmCalls()[0][0]).toBe('/api/receipts/8/confirm')
        expect(bodyOf(confirmCalls()[0])).toEqual({
          confirmations: [{ line_item_id: 11, confirmed: true, matched_name: 'Bee' }],
        })
      })
    })

    it('answers do not linger when the reload after a save fails', async () => {
      let itemCalls = 0
      await openKroger(() => { itemCalls += 1; return itemCalls === 1 ? twoUnsure() : null })
      fireEvent.click(yes('Match 1'))
      fireEvent.click(save())
      await waitFor(() => expect(itemFetches()).toHaveLength(2))
      await waitFor(() => expect(save()).toBeDisabled())
      expect(yes('Match 1')).toHaveAttribute('aria-pressed', 'false')
    })
  })

  describe('a save that does not go through', () => {
    it.each([
      ['resolves null', () => null],
      ['rejects', () => Promise.reject(new Error('offline'))],
    ])('keeps her answers when the request %s, and lets her try again', async (_label, outcome) => {
      await openKroger(twoUnsure(), outcome)
      fireEvent.click(yes('Match 1'))
      fireEvent.click(no('Other'))
      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(1))

      await waitFor(() => expect(save()).toBeEnabled())
      expect(yes('Match 1')).toHaveAttribute('aria-pressed', 'true')
      expect(no('Other')).toHaveAttribute('aria-pressed', 'true')
      expect(itemFetches()).toHaveLength(1)

      fireEvent.click(save())
      await waitFor(() => expect(confirmCalls()).toHaveLength(2))
    })
  })

  describe('submitting twice', () => {
    it('a second tap while Saving... sends no second request', async () => {
      let release: (v: unknown) => void = () => {}
      vi.mocked(fetchAPI).mockImplementation(((url: string) => {
        if (url === '/api/receipts') return Promise.resolve([receipt()])
        if (url.endsWith('/confirm')) return new Promise(r => { release = r })
        return Promise.resolve(twoUnsure())
      }) as never)
      render(<ReceiptScreen onSnapReceipt={vi.fn()} />)
      fireEvent.click(await screen.findByRole('button', { name: /Kroger/ }))
      await screen.findByText('RAW 1')
      fireEvent.click(yes('Match 1'))
      fireEvent.click(save())
      const saving = await screen.findByRole('button', { name: 'Saving...' })
      expect(saving).toBeDisabled()
      fireEvent.click(saving)
      expect(confirmCalls()).toHaveLength(1)
      release({})
      await waitFor(() => expect(screen.queryByRole('button', { name: 'Saving...' })).not.toBeInTheDocument())
      expect(confirmCalls()).toHaveLength(1)
    })

    it('two clicks in the same tick send exactly one request', async () => {
      vi.mocked(fetchAPI).mockImplementation(((url: string) => {
        if (url === '/api/receipts') return Promise.resolve([receipt()])
        if (url.endsWith('/confirm')) return new Promise(() => {})
        return Promise.resolve(twoUnsure())
      }) as never)
      render(<ReceiptScreen onSnapReceipt={vi.fn()} />)
      fireEvent.click(await screen.findByRole('button', { name: /Kroger/ }))
      await screen.findByText('RAW 1')
      fireEvent.click(yes('Match 1'))
      const button = save()
      // One act(): React has not re-rendered between the clicks, so only a ref can stop the second.
      act(() => { button.click(); button.click() })
      expect(confirmCalls()).toHaveLength(1)
    })
  })

  // Customer Panel copy (Nadia: Strunk & White; Linda: a failed save is never silent).
  describe('the words', () => {
    it('asks "Did I get them right?" about several unsure lines', async () => {
      await openKroger(twoUnsure())
      expect(screen.getByText("I couldn't read 2 lines clearly. For each, tap Yes if it's the item shown, or No if it isn't.")).toBeInTheDocument()
      expect(screen.queryByText(/Can you confirm/)).not.toBeInTheDocument()
    })

    it('asks "Did I get it right?" about one', async () => {
      await openKroger([low(1), item(2)])
      expect(screen.getByText("I couldn't read one line clearly. Tap Yes if it's the item shown, or No if it isn't.")).toBeInTheDocument()
      expect(screen.queryByText(/Can you confirm/)).not.toBeInTheDocument()
    })

    it('calls the button Save, and it stays true when she has only tapped no', async () => {
      await openKroger(twoUnsure())
      expect(screen.queryByRole('button', { name: 'Confirm matches' })).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
      fireEvent.click(no('Match 1'))
      expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    })

    it('says so when a save did not go through, and only then', async () => {
      await openKroger(twoUnsure(), () => null)
      expect(screen.queryByText('That did not save. Try again.')).not.toBeInTheDocument()
      fireEvent.click(yes('Match 1'))
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('That did not save. Try again.')
      expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    })

    it('takes the failure line away when she tries again, and when she leaves the receipt', async () => {
      let answer: unknown = null
      await openKroger(twoUnsure(), () => answer)
      fireEvent.click(yes('Match 1'))
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      await screen.findByRole('alert')

      answer = { confirmed: 1 }
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
      // The save went through and the receipt reloaded: nothing is answered, so Save is off again.
      await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled())

      answer = null
      fireEvent.click(yes('Match 1'))
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      await screen.findByRole('alert')
      fireEvent.click(screen.getByRole('button', { name: 'Receipts' }))
      fireEvent.click(await screen.findByRole('button', { name: /Kroger/ }))
      await screen.findByText('RAW 1')
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })
  })

  describe('tap targets', () => {
    it('are 44px square and 16px apart, and never shrink out of the row', async () => {
      await openKroger(twoUnsure())
      for (const name of ['Match 1', 'Other']) {
        for (const button of [yes(name), no(name)]) {
          expect(button.style.width).toBe('44px')
          expect(button.style.height).toBe('44px')
        }
      }
      const group = yes('Match 1').parentElement as HTMLElement
      expect(group).toContainElement(no('Match 1'))
      expect(group.style.gap).toBe('16px')
      expect(group.style.flexShrink).toBe('0')
      // The words give way instead: they may shrink below their content, so a long
      // receipt abbreviation wraps at 375px and at a 20px root font.
      const words = group.previousElementSibling as HTMLElement
      expect(words.style.minWidth).toBe('0px')
      expect(words.style.flexGrow).toBe('1')
    })
  })
})
