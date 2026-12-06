// A chime-in never replaces a message whose buttons are waiting for an answer.
import { describe, it, expect } from 'vitest'
import { pennyAwaitsAnswer } from './pennyBar'

const btn = (label: string) => ({ label, onClick: () => {} })

describe('pennyAwaitsAnswer', () => {
  it('no buttons: nothing is waiting, a chime may show', () => {
    expect(pennyAwaitsAnswer([], null)).toBe(false)
    expect(pennyAwaitsAnswer([], [])).toBe(false)
  })

  it('a question with buttons (the clear confirmation) is waiting', () => {
    expect(pennyAwaitsAnswer([btn('Yes, clear all 2 items'), btn('Cancel')], null)).toBe(true)
  })

  it('a toast\'s buttons are not a question: they belong to the toast, which outranks a chime while it lasts', () => {
    const review = [btn('Review')]
    expect(pennyAwaitsAnswer(review, review)).toBe(false)
  })

  it('a question typed after a toast is still waiting', () => {
    const review = [btn('Review')]
    expect(pennyAwaitsAnswer([btn('Clear 1 checked item'), btn('Cancel')], review)).toBe(true)
  })
})
