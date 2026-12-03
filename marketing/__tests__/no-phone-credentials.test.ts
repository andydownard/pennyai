import { describe, it, expect } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import path from 'node:path'

// Owner decision 2026-10-07: Groflo uses no phone numbers. A phone number is not a
// secret, so it can never be a credential. Two real numbers were once hard-coded
// as the allowlist of the feedback widget (shipped in the public bundle) and of
// the feedback function (CORS *). They are gone from shipped source, in any
// formatting, and so is every other phone-number-shaped string.
//
// Shipped source is everything under src/ and netlify/ except tests and
// node_modules. Test files may type the old numbers as negative-test input.

const ROOT = path.resolve(__dirname, '..')
const SCAN_DIRS = ['src', 'netlify']
const BINARY = /\.(png|jpe?g|gif|webp|ico|woff2?|ttf|eot)$/i
const TEST_FILE = /\.(test|spec)\.[cm]?[jt]sx?$/

function shippedFiles(dir: string): string[] {
  const out: string[] = []
  for (const name of readdirSync(dir)) {
    if (name === 'node_modules' || name === '__tests__') continue
    const full = path.join(dir, name)
    if (statSync(full).isDirectory()) out.push(...shippedFiles(full))
    else if (!TEST_FILE.test(name) && !BINARY.test(name)) out.push(full)
  }
  return out
}

const files = SCAN_DIRS.flatMap((d) => shippedFiles(path.join(ROOT, d)))
const rel = (f: string) => path.relative(ROOT, f)

// The two old allowlist numbers, as area code + exchange, in any separators.
const OLD_NUMBER_PATTERNS = [/310\D*486\D*\d{4}/, /626\D*404\D*\d{4}/]
const OLD_NUMBER_DIGITS = ['3104861833', '6264043580']
// Anything shaped like a North American phone number, formatted or not.
const ANY_PHONE_SHAPE = /\(?\d{3}\)?[ .-]?\d{3}[ .-]?\d{4}/
const BARE_TEN_DIGITS = /\b\d{10}\b/

function lineHits(test: (line: string) => boolean): string[] {
  const hits: string[] = []
  for (const f of files) {
    readFileSync(f, 'utf8')
      .split('\n')
      .forEach((line, i) => {
        if (test(line)) hits.push(`${rel(f)}:${i + 1}`)
      })
  }
  return hits
}

const hasOldNumber = (line: string) =>
  OLD_NUMBER_PATTERNS.some((re) => re.test(line)) ||
  OLD_NUMBER_DIGITS.some((n) => line.replace(/\D/g, '').includes(n))

describe('the scan itself', () => {
  it('reaches the files that once held the allowlist', () => {
    const names = files.map(rel)
    expect(names).toContain(path.join('src', 'components', 'FeedbackWidget.tsx'))
    expect(names).toContain(path.join('netlify', 'functions', 'feedback.mts'))
    expect(names.some((n) => n.includes('__tests__'))).toBe(false)
  })

  it('recognises the old numbers in every formatting a developer might use', () => {
    for (const line of [
      'const x = "3104861833"',
      'placeholder="(310) 486-1833"',
      '+1 (626) 404-3580',
      '310.486.1833',
      '626 404 3580',
      '6-2-6-4-0-4-3-5-8-0',
    ]) {
      expect(hasOldNumber(line), line).toBe(true)
    }
    expect(hasOldNumber('padding: 8rem 2rem 4rem')).toBe(false)
    expect(hasOldNumber('z-index: 9999')).toBe(false)
  })

  it('recognises phone-shaped strings and ignores ordinary numbers', () => {
    for (const s of ['(555) 555-0100', '555-555-0100', '555.555.0100', '5555550100']) {
      expect(ANY_PHONE_SHAPE.test(s), s).toBe(true)
    }
    for (const s of ['rgba(168,213,181,.15)', 'max-width: 720', 'v2.99.0', '2026-12-02']) {
      expect(ANY_PHONE_SHAPE.test(s), s).toBe(false)
    }
  })
})

describe('no phone number is a credential in shipped source', () => {
  it('has no ALLOWED_PHONES allowlist', () => {
    expect(lineHits((l) => l.includes('ALLOWED_PHONES'))).toEqual([])
  })

  it('has no bare 10-digit string', () => {
    expect(lineHits((l) => BARE_TEN_DIGITS.test(l))).toEqual([])
  })

  it('does not hold either old number, in any formatting', () => {
    expect(lineHits(hasOldNumber)).toEqual([])
  })

  it('holds no phone-number-shaped string at all, not even as a placeholder', () => {
    expect(lineHits((l) => ANY_PHONE_SHAPE.test(l))).toEqual([])
  })
})
