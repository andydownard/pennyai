import { describe, it, expect } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'

// CLAUDE.md vocabulary: users see "household", never "family" (B-R1).
function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return sourceFiles(p)
    if (!/\.(ts|tsx)$/.test(name)) return []
    if (/\.(test|spec)\.(ts|tsx)$/.test(name)) return []
    return [p]
  })
}

const LITERAL = /'(?:[^'\\\n]|\\.)*'|"(?:[^"\\\n]|\\.)*"|`(?:[^`\\]|\\.)*`/g
const JSX_TEXT = />([^<>{}]+)</g
const FAMILY = /\bfamil(y|ies)\b/i

/** Line numbers (1-based) of string literals, and in .tsx files JSX text, that say family. */
export function familyHits(text: string, isTsx: boolean): number[] {
  const hits: number[] = []
  const scan = (re: RegExp, pick: (m: RegExpMatchArray) => string) => {
    for (const m of text.matchAll(re)) {
      if (FAMILY.test(pick(m).replace(/font-?family/gi, ''))) {
        hits.push(text.slice(0, m.index).split('\n').length)
      }
    }
  }
  scan(LITERAL, (m) => m[0])
  if (isTsx) scan(JSX_TEXT, (m) => m[1])
  return hits
}

describe('familyHits scanner', () => {
  it('catches string literals', () => {
    expect(familyHits(`const a = 'your family'`, false)).toEqual([1])
  })
  it('catches plain JSX text, including an apostrophe', () => {
    expect(familyHits('<p>Invite your family to shop</p>', true)).toEqual([1])
    expect(familyHits("x\n<p>Don't forget your family</p>", true)).toEqual([2])
    expect(familyHits('<p>Families shop here</p>', true)).toEqual([1])
  })
  it('ignores fontFamily and font-family', () => {
    expect(familyHits(`style={{ fontFamily: FONT }} // 'font-family'`, true)).toEqual([])
  })
})

describe('user-facing copy vocabulary', () => {
  it('has no "family" or "families" in string literals or JSX text under src', () => {
    const offenders: string[] = []
    for (const file of sourceFiles(join(__dirname))) {
      for (const line of familyHits(readFileSync(file, 'utf8'), file.endsWith('.tsx'))) {
        offenders.push(`${file.replace(__dirname, 'src')}:${line}`)
      }
    }
    expect(offenders).toEqual([])
  })
})
