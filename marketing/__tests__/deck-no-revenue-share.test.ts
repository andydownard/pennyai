import { describe, it, expect } from 'vitest'
import { readFileSync } from 'node:fs'
import path from 'node:path'

// Owner decision 2026-11-05: the 30% revenue share to users is removed. The deck
// exists twice: the file the site serves (public/deck/index.html) and the source
// copy the deck server reads (deck/deck.html). Neither may promise a share.

const ROOT = path.resolve(__dirname, '..')
const DECKS = ['public/deck/index.html', 'deck/deck.html']
const read = (rel: string) => readFileSync(path.join(ROOT, rel), 'utf8')
const occurrences = (haystack: string, needle: string) => haystack.split(needle).length - 1

describe.each(DECKS)('%s promises no revenue share', (rel) => {
  const html = read(rel)

  it('drops the 30% line on the unit-economics slide', () => {
    expect(html).not.toContain('shares 30%')
    expect(html).not.toContain('introduce friends')
    expect(html).not.toContain('$0 CAC')
  })

  it('leaves no empty box where that line was', () => {
    const start = html.indexOf('data-slide="6"')
    const end = html.indexOf('data-slide="7"')
    expect(start).toBeGreaterThan(-1)
    expect(end).toBeGreaterThan(start)
    const slide = html.slice(start, end)
    expect(slide).toContain('Where the money comes from')
    expect(slide).not.toMatch(/<div[^>]*>\s*<\/div>/)
  })

  it('drops the "share in the profits" sentence on the financing slide', () => {
    expect(html).not.toContain('share in the profits')
    expect(html).not.toContain('by using Penny and sharing with your friends')
  })

  it('says only "Share Groflo with your friends." in its place, once', () => {
    expect(occurrences(html, 'Share Groflo with your friends.')).toBe(1)
    expect(html).toContain('Every coupon redeemed generates revenue.')
  })

  it('keeps the savings claim the deck-content lock requires', () => {
    expect(html).toMatch(/Saving families \$100\/month on groceries\./)
  })
})

describe('the two deck copies agree on the replacement', () => {
  it('both end the financing paragraph with the same sentence', () => {
    const tail = (rel: string) => {
      const html = read(rel)
      const at = html.indexOf('Every coupon redeemed generates revenue.')
      return html.slice(at, html.indexOf('</p>', at)).replace(/\s+/g, ' ').trim()
    }
    expect(tail(DECKS[0])).toBe(tail(DECKS[1]))
  })
})
