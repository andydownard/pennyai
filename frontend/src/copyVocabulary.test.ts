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

describe('user-facing copy vocabulary', () => {
  it('has no "family" or "families" in string literals under src', () => {
    const literal = /'(?:[^'\\\n]|\\.)*'|"(?:[^"\\\n]|\\.)*"|`(?:[^`\\]|\\.)*`/g
    const offenders: string[] = []
    for (const file of sourceFiles(join(__dirname))) {
      const text = readFileSync(file, 'utf8')
      for (const m of text.matchAll(literal)) {
        const s = m[0].replace(/font-?family/gi, '')
        if (/\bfamil(y|ies)\b/i.test(s)) {
          const line = text.slice(0, m.index).split('\n').length
          offenders.push(`${file.replace(__dirname, 'src')}:${line}`)
        }
      }
    }
    expect(offenders).toEqual([])
  })
})
