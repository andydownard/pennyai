// The brand portal (frontend-brand) has no test runner of its own, so its
// deal-field save is tested from here. PANEL-C B7: the server's refusal text
// reaches the brand as given, and a refusal is never an unhandled rejection.
import { describe, it, expect, vi } from 'vitest'
import { saveFieldError } from '../../frontend-brand/src/fieldSave'

const FLOOR = 'Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt.'

describe('brand portal saveFieldError', () => {
  it('returns empty on success', async () => {
    expect(await saveFieldError(() => Promise.resolve({ message: 'Deal updated' }))).toBe('')
  })

  it('returns the server refusal text as given', async () => {
    expect(await saveFieldError(() => Promise.reject(new Error(FLOOR)))).toBe(FLOOR)
  })

  it('never rejects, whatever is thrown', async () => {
    const put = vi.fn(() => Promise.reject('boom'))
    await expect(saveFieldError(put)).resolves.toBe('Failed to update deal')
    expect(put).toHaveBeenCalledTimes(1)
  })

  it('does not show the internal session marker', async () => {
    expect(await saveFieldError(() => Promise.reject(new Error('UNAUTHORIZED')))).toBe('Failed to update deal')
  })
})
