import { describe, expect, it } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import * as S from './styles'

// FIX_LIST row 45: no text under 13 px, and form fields at 16 px so iOS does not zoom.
const FLOOR_PX = 13
// SwapCard belongs to the swap lane, which is rewriting it; it takes the floor there.
const OWNED_ELSEWHERE = new Set(['components/SwapCard.tsx'])

function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return sourceFiles(p)
    if (!/\.(ts|tsx)$/.test(name) || /\.(test|spec)\.(ts|tsx)$/.test(name)) return []
    return [p]
  })
}

const toPx = (n: string, unit: string) => parseFloat(n) * (unit === 'rem' || unit === 'em' ? 16 : 1)

/** "file:line size" for every literal font size under the floor. */
export function smallFonts(src: string): string[] {
  const out: string[] = []
  // style objects, CSS text, and SVG/JSX attributes (fontSize="9" or fontSize={9}).
  const re = /fontSize:\s*(?:['"`](\d*\.?\d+)(px|rem|em)['"`]|(\d*\.?\d+)\b(?!\s*[*/+-]))|font-size:\s*(\d*\.?\d+)(px|rem|em)|fontSize=(?:"|\{)\s*(\d*\.?\d+)\s*(?:"|\})/g
  for (const m of src.matchAll(re)) {
    // An icon's glyph drawn in its own viewBox units is part of the icon, not text.
    const line = src.slice(src.lastIndexOf('\n', m.index) + 1, src.indexOf('\n', m.index) >>> 0)
    if (m[6] && line.includes('data-icon-glyph')) continue
    const px = m[1] ? toPx(m[1], m[2]) : m[3] ? parseFloat(m[3]) : m[4] ? toPx(m[4], m[5]) : parseFloat(m[6])
    if (px < FLOOR_PX) out.push(`${src.slice(0, m.index).split('\n').length} ${m[0]}`)
  }
  return out
}

describe('font size floor', () => {
  it('the scanner sees string, number and CSS sizes', () => {
    expect(smallFonts(`a = { fontSize: '0.625rem' }`)).toHaveLength(1)
    expect(smallFonts(`a = { fontSize: '11px' }`)).toHaveLength(1)
    expect(smallFonts(`a = { fontSize: 12 }`)).toHaveLength(1)
    expect(smallFonts(`.x { font-size: 10px; }`)).toHaveLength(1)
    expect(smallFonts(`<text fontSize="9">x</text>`)).toHaveLength(1)
    expect(smallFonts(`<text fontSize={8}>x</text>`)).toHaveLength(1)
    expect(smallFonts(`<text data-icon-glyph fontSize="7">%</text>`)).toEqual([])
    expect(smallFonts(`a = { fontSize: '0.8125rem', b: '13px' }; c = { fontSize: 14 }`)).toEqual([])
  })

  it('every named size is at least 13 px', () => {
    for (const [name, v] of Object.entries(S)) {
      if (!/^FONT_[0-9A-Z]+$/.test(name) || typeof v !== 'string') continue
      const m = v.match(/^(\d*\.?\d+)(px|rem)$/)
      if (m) expect(toPx(m[1], m[2]), name).toBeGreaterThanOrEqual(FLOOR_PX)
    }
  })

  it('no literal font size under 13 px in src', () => {
    const offenders: string[] = []
    for (const file of sourceFiles(__dirname)) {
      if (OWNED_ELSEWHERE.has(file.slice(__dirname.length + 1))) continue
      for (const hit of smallFonts(readFileSync(file, 'utf8'))) offenders.push(`${file.replace(__dirname, 'src')}:${hit}`)
    }
    expect(offenders).toEqual([])
  })
})

describe('form fields', () => {
  it('index.html sets every input, select and textarea to at least 16 px', () => {
    const html = readFileSync(join(__dirname, '..', 'index.html'), 'utf8')
    expect(html).toMatch(/input,\s*select,\s*textarea\s*\{\s*font-size:\s*max\(16px,\s*1rem\)\s*!important;?\s*\}/)
  })
})
