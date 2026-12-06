// An ambient chime never replaces a question whose buttons wait for an answer.
import { describe, it, expect } from 'vitest'
import { asQuestion, pennyAwaitsAnswer } from './pennyBar'

const btn = (label: string) => ({ label, onClick: () => {} })

describe('pennyAwaitsAnswer', () => {
  it('no buttons: nothing is waiting', () => {
    expect(pennyAwaitsAnswer([])).toBe(false)
    expect(pennyAwaitsAnswer(asQuestion([]))).toBe(false)
  })

  it('a marked question (the clear confirmation) is waiting', () => {
    const q = asQuestion([btn('Yes, clear all 2 items'), btn('Cancel')])
    expect(pennyAwaitsAnswer(q)).toBe(true)
  })

  it('buttons that are not a question do not wait: the done message, prompts, retries, toasts', () => {
    expect(pennyAwaitsAnswer([btn('Save List'), btn('Clear checked items')])).toBe(false)
    expect(pennyAwaitsAnswer([btn('Try again')])).toBe(false)
    expect(pennyAwaitsAnswer([btn('Review')])).toBe(false)
  })

  it('the mark belongs to the array, not to its labels', () => {
    asQuestion([btn('Cancel')])
    expect(pennyAwaitsAnswer([btn('Cancel')])).toBe(false)
  })

  it('asQuestion hands back the same array', () => {
    const b = [btn('Cancel')]
    expect(asQuestion(b)).toBe(b)
  })
})
