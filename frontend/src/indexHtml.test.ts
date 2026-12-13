import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

// Link previews and trackers in index.html (FIX_LIST rows 41 and 51).
const html = readFileSync(join(__dirname, '..', 'index.html'), 'utf8')
const meta = (attr: string, name: string) =>
  html.match(new RegExp(`<meta ${attr}="${name}" content="([^"]*)"`))?.[1]

describe('index.html', () => {
  it('points link previews at the live host, with absolute image URLs', () => {
    expect(meta('property', 'og:url')).toBe('https://groflo.rallytasks.com')
    expect(meta('property', 'og:image')).toMatch(/^https:\/\/groflo\.rallytasks\.com\//)
    expect(meta('name', 'twitter:image')).toMatch(/^https:\/\/groflo\.rallytasks\.com\//)
    expect(html).not.toMatch(/app\.groflo\.io/)
  })

  it('loads no Google Analytics', () => {
    expect(html).not.toMatch(/googletagmanager|google-analytics|gtag/)
  })

  it('keeps the og:title the server swaps for invite and referral links', () => {
    expect(meta('property', 'og:title')).toBeTruthy()
    expect(meta('name', 'twitter:title')).toBe(meta('property', 'og:title'))
  })
})
