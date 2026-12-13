/// <reference types="node" />
import { existsSync, readFileSync } from 'node:fs'
import path from 'node:path'
import type { ComponentType } from 'react'
import { render } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect } from 'vitest'
import Privacy from '../pages/Privacy'
import Terms from '../pages/Terms'

// Owner decision 2026-10-07: Groflo never uses Twilio or phone numbers, and there
// is no texting. The app serves the owner's legal text at /privacy and /terms
// (handlePrivacyPolicy and handleTerms in handlers_admin.go). The marketing pages
// are a section-for-section copy of that text: same headings, same sentences,
// same Effective date. The Go text is the source; these tests read it.

// ---------------------------------------------------------------------------
// The Go text
// ---------------------------------------------------------------------------

const GO_FILE = path.resolve(__dirname, '..', '..', '..', 'handlers_admin.go')

interface Block {
  tag: string
  text: string
  strong: string[]
  links: string[]
}

const decode = (s: string) =>
  s
    .replace(/&nbsp;/g, ' ')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, '&')
const squash = (s: string) => s.replace(/\s+/g, ' ').trim()
const strip = (html: string) => squash(decode(html.replace(/<[^>]+>/g, '')))

function goSource(): string {
  if (!existsSync(GO_FILE)) {
    throw new Error(
      `The marketing Privacy and Terms pages mirror the legal text the app serves, which lives in ${GO_FILE}. ` +
        'That file is missing, so the mirror cannot be checked. Run these tests from a full checkout of the repository.'
    )
  }
  return readFileSync(GO_FILE, 'utf8')
}

/** The HTML body a Go legal handler passes to legalPageHTML, with the Effective date filled in. */
function goBody(fn: 'handlePrivacyPolicy' | 'handleTerms'): string {
  const src = goSource()
  const start = src.indexOf(`func ${fn}(`)
  if (start < 0) throw new Error(`handlers_admin.go no longer defines ${fn}`)
  const end = src.indexOf('\n}\n', start)
  const fnSrc = src.slice(start, end)
  const date = /const legalEffectiveDate = "([^"]+)"/.exec(src)?.[1]
  if (!date) throw new Error('handlers_admin.go no longer defines legalEffectiveDate')
  return fnSrc.slice(fnSrc.indexOf('`') + 1, fnSrc.lastIndexOf('`')).replace('`+legalEffectiveDate+`', date)
}

function goBlocks(fn: 'handlePrivacyPolicy' | 'handleTerms'): Block[] {
  const blocks: Block[] = []
  for (const m of goBody(fn).matchAll(/<(h1|h2|p|li)(?:\s[^>]*)?>([\s\S]*?)<\/\1>/g)) {
    blocks.push({
      tag: m[1],
      text: strip(m[2]),
      strong: [...m[2].matchAll(/<strong>([\s\S]*?)<\/strong>/g)].map((s) => strip(s[1])),
      links: [...m[2].matchAll(/<a\s+href="([^"]+)"/g)].map((a) => a[1]),
    })
  }
  return blocks
}

// ---------------------------------------------------------------------------
// The rendered marketing pages
// ---------------------------------------------------------------------------

function renderPage(Page: ComponentType) {
  return render(
    <MemoryRouter>
      <Page />
    </MemoryRouter>
  )
}

function renderedBlocks(Page: ComponentType): Block[] {
  const { container } = renderPage(Page)
  return [...container.querySelectorAll('h1, h2, p, li')].map((el) => ({
    tag: el.tagName.toLowerCase(),
    text: squash(el.textContent || ''),
    strong: [...el.querySelectorAll('strong')].map((s) => squash(s.textContent || '')),
    links: [...el.querySelectorAll('a')].map((a) => a.getAttribute('href') || ''),
  }))
}

function renderedText(Page: ComponentType): string {
  const { container } = renderPage(Page)
  return squash(container.textContent || '')
}

const effectiveOf = (text: string) => /Effective: ([A-Z][a-z]+ \d{1,2}, \d{4})/.exec(text)?.[1]

// ---------------------------------------------------------------------------
// Privacy
// ---------------------------------------------------------------------------

describe('Privacy mirrors the app and describes no retired practice', () => {
  it('has no SMS program, Twilio, Google sign-in, passwords, magic links or phone-number sign-up', () => {
    const text = renderedText(Privacy)
    for (const retired of [/SMS/, /Twilio/, /bcrypt/, /magic link/i, /sign in with Google/i, /phone number, optional email/, /Google (sign-in|account|login)/i]) {
      expect(text).not.toMatch(retired)
    }
  })

  it('has none of the SMS compliance language', () => {
    const text = renderedText(Privacy)
    for (const gone of [/STOP/, /HELP/, /Message and data rates/, /Message frequency/, /US mobile/, /mobile information/]) {
      expect(text).not.toMatch(gone)
    }
  })

  it('says Groflo does not text and does not collect phone numbers, and names Clerk', () => {
    const text = renderedText(Privacy)
    expect(text).toContain('Groflo does not send or receive text messages and does not collect phone numbers.')
    expect(text).toContain('Clerk')
  })

  it('mentions a phone number only to say none is collected', () => {
    const text = renderedText(Privacy)
    expect(text.match(/phone numbers?/gi)).toHaveLength(1)
  })

  it('says Stripe takes payments from brand partners, not that it pays shoppers (after OPS-3)', () => {
    const text = renderedText(Privacy)
    expect(text).toContain('payments from brand partners')
    expect(text).not.toContain('payouts to you')
  })

  it('drops the sentence that is not in the app text (mailing address)', () => {
    expect(renderedText(Privacy)).not.toContain('Mailing address available on request.')
  })

  it('is a section-for-section copy of handlePrivacyPolicy: every h1, h2, p and li, in order', () => {
    expect(renderedBlocks(Privacy)).toEqual(goBlocks('handlePrivacyPolicy'))
  })

  it('has exactly twelve numbered sections, as the app does', () => {
    const blocks = renderedBlocks(Privacy)
    expect(blocks.filter((b) => b.tag === 'h2')).toHaveLength(12)
    expect(goBlocks('handlePrivacyPolicy').filter((b) => b.tag === 'h2')).toHaveLength(12)
  })
})

// ---------------------------------------------------------------------------
// Terms
// ---------------------------------------------------------------------------

describe('Terms mirrors the app and has no SMS program', () => {
  it('has no SMS messaging program, mobile-phone requirement or wallet', () => {
    const text = renderedText(Terms)
    for (const gone of [/SMS messaging program/, /mobile phone/i, /US mobile/, /in-app wallet/, /wallet/i, /cash/i]) {
      expect(text).not.toMatch(gone)
    }
  })

  it('has none of the SMS compliance language', () => {
    const text = renderedText(Terms)
    for (const gone of [/STOP/, /HELP/, /Message and data rates/, /Message frequency/, /Google/]) {
      expect(text).not.toMatch(gone)
    }
  })

  it('has a No texting section', () => {
    const text = renderedText(Terms)
    expect(text).toContain('3. No texting')
    expect(text).toContain('Groflo does not send or receive text messages.')
  })

  it('keeps the allergen warning and the age requirement', () => {
    const text = renderedText(Terms)
    expect(text).toContain('Always check labels for allergens.')
    expect(text).toContain('You must be at least 13 years old to use Groflo.')
  })

  it('says the rebate appears in Earnings and is paid after the purchase is verified (after OPS-3)', () => {
    const text = renderedText(Terms)
    expect(text).toContain('appears in Earnings')
    expect(text).toContain('We pay rebates after we verify the purchase.')
  })

  it('drops the sentence that is not in the app text (see our Privacy Policy)', () => {
    expect(renderedText(Terms)).not.toContain('see our Privacy Policy')
  })

  it('is a section-for-section copy of handleTerms: every h1, h2, p and li, in order', () => {
    expect(renderedBlocks(Terms)).toEqual(goBlocks('handleTerms'))
  })

  it('has exactly thirteen numbered sections, as the app does', () => {
    expect(renderedBlocks(Terms).filter((b) => b.tag === 'h2')).toHaveLength(13)
    expect(goBlocks('handleTerms').filter((b) => b.tag === 'h2')).toHaveLength(13)
  })
})

// ---------------------------------------------------------------------------
// Both pages
// ---------------------------------------------------------------------------

describe('both legal pages keep their structure and agree with the app on the date', () => {
  it('shows the same Effective date on all four pages: app and marketing, privacy and terms', () => {
    const dates = [
      effectiveOf(goBody('handlePrivacyPolicy')),
      effectiveOf(goBody('handleTerms')),
      effectiveOf(renderedText(Privacy)),
      effectiveOf(renderedText(Terms)),
    ]
    expect(dates[0]).toBeDefined()
    expect(new Set(dates).size).toBe(1)
    expect(dates[0]).not.toBe('April 7, 2026')
    expect(dates[0]).not.toBe('October 7, 2026')
  })

  it.each([
    ['Privacy', Privacy, 'Privacy Policy'],
    ['Terms', Terms, 'Terms of Service'],
  ])('%s keeps one h1, its legal-page wrapper, the Groflo logo and its document title', (_name, Page, title) => {
    const { container } = renderPage(Page)
    expect(container.querySelectorAll('h1')).toHaveLength(1)
    expect(container.querySelector('section.legal-page')).not.toBeNull()
    const logos = container.querySelectorAll('img')
    expect(logos).toHaveLength(1)
    expect(logos[0].getAttribute('alt')).toBe('Groflo')
    expect(document.title).toContain(title)
  })

  it('Privacy links privacy@groflo.io as mailto anchors', () => {
    const { container } = renderPage(Privacy)
    const anchors = [...container.querySelectorAll('a')]
    expect(anchors.length).toBeGreaterThan(0)
    for (const a of anchors) expect(a.getAttribute('href')).toBe('mailto:privacy@groflo.io')
  })

  it('Terms links privacy@, legal@ and support@groflo.io as mailto anchors', () => {
    const { container } = renderPage(Terms)
    const hrefs = new Set([...container.querySelectorAll('a')].map((a) => a.getAttribute('href')))
    expect(hrefs).toEqual(new Set(['mailto:privacy@groflo.io', 'mailto:legal@groflo.io', 'mailto:support@groflo.io']))
  })
})
