import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import FeedbackWidget from '../components/FeedbackWidget'

// Owner decision 2026-10-07: Groflo uses no phone numbers, and a phone number is
// not a credential. The widget used to admit two hard-coded numbers; it now admits
// no one. The numbers below are typed only as negative-test input.
const OLD_NUMBERS = ['3104861833', '6264043580']
const OLD_NUMBER_FORMS = [
  '3104861833',
  '+13104861833',
  '(310) 486-1833',
  '310-486-1833',
  '6264043580',
  '+16264043580',
  '(626) 404-3580',
  '626.404.3580',
]
const NOT_AUTHORIZED = "That number isn't authorized for feedback."

beforeEach(() => {
  localStorage.clear()
})

afterEach(() => {
  vi.restoreAllMocks()
})

async function openDialog() {
  const user = userEvent.setup()
  render(<FeedbackWidget />)
  await user.click(screen.getByLabelText('Product feedback'))
  return user
}

// The phone input is the only text box while the gate shows.
const phoneInput = () => screen.getByRole('textbox')

describe('FeedbackWidget', () => {
  it('renders the lightbulb FAB', () => {
    render(<FeedbackWidget />)
    expect(screen.getByLabelText('Product feedback')).toBeInTheDocument()
  })

  it('opens the dialog on FAB click', async () => {
    await openDialog()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })

  it('shows phone verification gate when not authorized', async () => {
    await openDialog()
    expect(screen.getByText('Verify Your Number')).toBeInTheDocument()
    expect(phoneInput()).toBeInTheDocument()
  })

  it('rejects unauthorized phone numbers', async () => {
    const user = await openDialog()
    await user.type(phoneInput(), '5551234567')
    await user.click(screen.getByText('Verify'))
    expect(screen.getByText(NOT_AUTHORIZED)).toBeInTheDocument()
  })

  it('closes dialog on backdrop click', async () => {
    const user = await openDialog()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await user.click(document.querySelector('.fb-backdrop')!)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  // ===== NO PHONE NUMBER IS A CREDENTIAL =====
  describe('admits no one', () => {
    it.each(OLD_NUMBER_FORMS)('typing %s and pressing Verify shows the error and opens nothing', async (num) => {
      const fetchSpy = vi.spyOn(globalThis, 'fetch')
      const user = await openDialog()
      await user.type(phoneInput(), num)
      await user.click(screen.getByText('Verify'))
      expect(screen.getByText(NOT_AUTHORIZED)).toBeInTheDocument()
      expect(screen.getByText('Verify Your Number')).toBeInTheDocument()
      expect(screen.queryByText('Product Feedback')).not.toBeInTheDocument()
      expect(screen.queryByPlaceholderText(/What's on your mind/)).not.toBeInTheDocument()
      expect(fetchSpy).not.toHaveBeenCalled()
      expect(localStorage.getItem('fb_phone')).toBeNull()
    })

    it.each(OLD_NUMBER_FORMS)('typing %s and pressing Enter shows the same error', async (num) => {
      const fetchSpy = vi.spyOn(globalThis, 'fetch')
      const user = await openDialog()
      await user.type(phoneInput(), `${num}{Enter}`)
      expect(screen.getByText(NOT_AUTHORIZED)).toBeInTheDocument()
      expect(screen.queryByText('Product Feedback')).not.toBeInTheDocument()
      expect(fetchSpy).not.toHaveBeenCalled()
      expect(localStorage.getItem('fb_phone')).toBeNull()
    })

    it('shows the error again on a second Verify, never a form (idempotent)', async () => {
      const user = await openDialog()
      await user.type(phoneInput(), OLD_NUMBERS[0])
      await user.click(screen.getByText('Verify'))
      await user.click(screen.getByText('Verify'))
      expect(screen.getAllByText(NOT_AUTHORIZED)).toHaveLength(1)
      expect(screen.queryByText('Product Feedback')).not.toBeInTheDocument()
    })

    it.each(OLD_NUMBERS)('a stored fb_phone of %s does not open the form and is sent nowhere', async (num) => {
      localStorage.setItem('fb_phone', num)
      const fetchSpy = vi.spyOn(globalThis, 'fetch')
      const user = await openDialog()
      expect(screen.getByText('Verify Your Number')).toBeInTheDocument()
      expect(screen.queryByText('Product Feedback')).not.toBeInTheDocument()
      expect(screen.queryByPlaceholderText(/What's on your mind/)).not.toBeInTheDocument()
      expect(screen.queryByLabelText('View history')).not.toBeInTheDocument()
      expect(screen.queryByText('Send')).not.toBeInTheDocument()
      await user.click(screen.getByText('Verify'))
      expect(screen.getByText(NOT_AUTHORIZED)).toBeInTheDocument()
      expect(fetchSpy).not.toHaveBeenCalled()
      // The widget neither opens on, rewrites nor clears what the browser holds.
      expect(localStorage.getItem('fb_phone')).toBe(num)
    })

    it('does not write any number to localStorage', async () => {
      const setItem = vi.spyOn(Storage.prototype, 'setItem')
      const user = await openDialog()
      await user.type(phoneInput(), OLD_NUMBERS[1])
      await user.click(screen.getByText('Verify'))
      expect(setItem).not.toHaveBeenCalled()
    })

    it('shows no example number in the phone input', async () => {
      await openDialog()
      expect(phoneInput()).not.toHaveAttribute('placeholder')
      expect(document.body.innerHTML).not.toMatch(/\(?\d{3}\)?[ .-]?\d{3}[ .-]?\d{4}/)
    })
  })

  // ===== FAB BUTTON =====
  describe('FAB button', () => {
    it('has aria-label "Product feedback"', () => {
      render(<FeedbackWidget />)
      const fab = screen.getByLabelText('Product feedback')
      expect(fab.tagName).toBe('BUTTON')
    })

    it('has title attribute "Product feedback"', () => {
      render(<FeedbackWidget />)
      const fab = screen.getByLabelText('Product feedback')
      expect(fab).toHaveAttribute('title', 'Product feedback')
    })

    it('has fb-fab class for styling', () => {
      render(<FeedbackWidget />)
      const fab = document.querySelector('.fb-fab')
      expect(fab).toBeInTheDocument()
    })

    it('renders a lightbulb SVG icon', () => {
      render(<FeedbackWidget />)
      const fab = document.querySelector('.fb-fab')
      const svg = fab?.querySelector('svg')
      expect(svg).toBeInTheDocument()
      expect(svg?.getAttribute('width')).toBe('16')
      expect(svg?.getAttribute('height')).toBe('16')
    })

    it('FAB is hidden when dialog is open', async () => {
      await openDialog()
      expect(document.querySelector('.fb-fab')).not.toBeInTheDocument()
    })

    it('FAB reappears when dialog is closed', async () => {
      const user = await openDialog()
      expect(document.querySelector('.fb-fab')).not.toBeInTheDocument()
      await user.click(document.querySelector('.fb-backdrop')!)
      expect(document.querySelector('.fb-fab')).toBeInTheDocument()
    })
  })

  // ===== DIALOG ATTRIBUTES =====
  describe('dialog attributes', () => {
    it('dialog has role="dialog"', async () => {
      await openDialog()
      expect(screen.getByRole('dialog')).toBeInTheDocument()
    })

    it('dialog has aria-modal="true"', async () => {
      await openDialog()
      expect(screen.getByRole('dialog')).toHaveAttribute('aria-modal', 'true')
    })

    it('dialog has aria-label "Product feedback"', async () => {
      await openDialog()
      expect(screen.getByRole('dialog')).toHaveAttribute('aria-label', 'Product feedback')
    })

    it('backdrop has fb-backdrop class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-backdrop')).toBeInTheDocument()
    })
  })

  // ===== PHONE VERIFICATION DETAILS =====
  describe('phone verification details', () => {
    it('shows instructional text before phone input', async () => {
      await openDialog()
      expect(screen.getByText('Enter your phone number to submit feedback.')).toBeInTheDocument()
    })

    it('phone input has type="tel"', async () => {
      await openDialog()
      expect(phoneInput()).toHaveAttribute('type', 'tel')
    })

    it('phone input has fb-phone-input class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-phone-input')).toBeInTheDocument()
    })

    it('verify button has fb-verify-btn class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-verify-btn')).toBeInTheDocument()
    })

    it('clears error when phone input changes', async () => {
      const user = await openDialog()
      await user.type(phoneInput(), '1234567890')
      await user.click(screen.getByText('Verify'))
      expect(screen.getByText(NOT_AUTHORIZED)).toBeInTheDocument()
      await user.type(phoneInput(), '0')
      expect(screen.queryByText(NOT_AUTHORIZED)).not.toBeInTheDocument()
    })

    it('error message has fb-error class', async () => {
      const user = await openDialog()
      await user.type(phoneInput(), '0000000000')
      await user.click(screen.getByText('Verify'))
      const errorEl = document.querySelector('.fb-error')
      expect(errorEl).toBeInTheDocument()
      expect(errorEl?.textContent).toBe(NOT_AUTHORIZED)
    })
  })

  // ===== DIALOG HEADER =====
  describe('dialog header', () => {
    it('has a close button with aria-label "Close"', async () => {
      await openDialog()
      expect(screen.getByLabelText('Close')).toBeInTheDocument()
    })

    it('close button has fb-close class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-close')).toBeInTheDocument()
    })

    it('shows title "Verify Your Number" when not authorized', async () => {
      await openDialog()
      expect(screen.getByText('Verify Your Number')).toBeInTheDocument()
    })

    it('title has fb-title class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-title')).toBeInTheDocument()
    })

    it('header has fb-header class', async () => {
      await openDialog()
      expect(document.querySelector('.fb-header')).toBeInTheDocument()
    })
  })

  // ===== CLOSE BEHAVIOR =====
  describe('close behavior', () => {
    it('close button closes the dialog', async () => {
      const user = await openDialog()
      expect(screen.getByRole('dialog')).toBeInTheDocument()
      await user.click(screen.getByLabelText('Close'))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    it('FAB reappears after closing dialog', async () => {
      const user = await openDialog()
      await user.click(screen.getByLabelText('Close'))
      expect(screen.getByLabelText('Product feedback')).toBeInTheDocument()
    })
  })

  // ===== BRAND CONSISTENCY =====
  describe('brand consistency', () => {
    it('does not use corporate jargon in phone gate text', async () => {
      await openDialog()
      const gateText = document.querySelector('.fb-phone-gate')?.textContent || ''
      expect(gateText).not.toMatch(/\bsynergy\b/i)
      expect(gateText).not.toMatch(/\bleverage\b/i)
    })
  })

  // ===== STYLES =====
  describe('embedded styles', () => {
    it('renders a style element with CSS', () => {
      render(<FeedbackWidget />)
      const styles = document.querySelectorAll('style')
      const fbStyles = Array.from(styles).find(s => s.textContent?.includes('.fb-fab'))
      expect(fbStyles).toBeTruthy()
    })
  })
})
