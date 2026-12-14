// ErrorBoundary is the last line: a screen that throws while rendering becomes
// a calm message with a Reload button instead of a blank page, and the error is
// reported. Reporting must never break the message itself.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import type { ReactElement } from 'react'

const captureException = vi.fn()
vi.mock('@sentry/react', () => ({ captureException: (...args: unknown[]) => captureException(...args) }))

import { ErrorBoundary } from './ErrorBoundary'

const boom = new Error('boom')
function Broken(): ReactElement {
  throw boom
}

// React and jsdom both print the error a boundary catches; this one is expected.
const expected = (e: ErrorEvent) => { if (e.error === boom) e.preventDefault() }

describe('ErrorBoundary', () => {
  beforeEach(() => {
    captureException.mockReset()
    window.addEventListener('error', expected)
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })
  afterEach(() => {
    window.removeEventListener('error', expected)
    vi.restoreAllMocks()
  })

  it('shows the screen when nothing breaks', () => {
    render(<ErrorBoundary><p>Your list</p></ErrorBoundary>)
    expect(screen.getByText('Your list')).toBeInTheDocument()
    expect(screen.queryByText('Something went wrong')).not.toBeInTheDocument()
  })

  it('replaces a screen that breaks with a calm message and a way out, not a blank page', () => {
    render(<ErrorBoundary><Broken /></ErrorBoundary>)
    expect(screen.getByText('Something went wrong')).toBeInTheDocument()
    expect(screen.getByText('Please reload to continue.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reload' })).toBeInTheDocument()
  })

  it('reports the error, with where in the screen it happened', async () => {
    render(<ErrorBoundary><Broken /></ErrorBoundary>)
    await vi.waitFor(() => expect(captureException).toHaveBeenCalledTimes(1))
    expect(captureException).toHaveBeenCalledWith(boom, {
      contexts: { react: { componentStack: expect.stringContaining('Broken') } },
    })
  })

  it('a failure to report never breaks the message', async () => {
    captureException.mockImplementation(() => { throw new Error('reporting is down') })
    const unhandled = vi.fn()
    process.on('unhandledRejection', unhandled)
    try {
      render(<ErrorBoundary><Broken /></ErrorBoundary>)
      await vi.waitFor(() => expect(captureException).toHaveBeenCalledTimes(1))
      await new Promise(r => setTimeout(r, 0))

      expect(unhandled).not.toHaveBeenCalled()
      expect(screen.getByText('Something went wrong')).toBeInTheDocument()
    } finally {
      process.off('unhandledRejection', unhandled)
    }
  })

  it('Reload loads the page again', () => {
    const realLocation = window.location
    const reload = vi.fn()
    Object.defineProperty(window, 'location', { value: { ...realLocation, reload }, writable: true, configurable: true })
    try {
      render(<ErrorBoundary><Broken /></ErrorBoundary>)
      fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
      expect(reload).toHaveBeenCalledTimes(1)
    } finally {
      Object.defineProperty(window, 'location', { value: realLocation, writable: true, configurable: true })
    }
  })
})
