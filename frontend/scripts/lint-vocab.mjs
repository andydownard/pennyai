// Vocabulary lint (G24/G26): fails when user-facing text in frontend/src uses
// words the brand forbids (CLAUDE.md vocabulary table). Run: npm run lint:vocab
//
// "User-facing" means string literals and JSX text. Comments and test files are
// not checked. index.html and public/manifest.json (link previews and the
// install sheet) are checked as plain text, HTML comments aside.
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

export const FORBIDDEN = [
  { re: /\bAI\b/, label: 'AI' },
  { re: /\bassistant\b/i, label: 'assistant' },
  { re: /\bcarts?\b/i, label: 'cart' },
  { re: /\bchatbot\b/i, label: 'chatbot' },
  { re: /\bbot\b/i, label: 'bot' },
  { re: /\bThriftly\b/i, label: 'Thriftly' },
  { re: /\bthrift\.ly\b/i, label: 'thrift.ly' },
  { re: /\bfamily\b/i, label: 'family' },
  { re: /\bfamilies\b/i, label: 'families' },
]

// Splits source into string-literal bodies and the remaining code, dropping
// comments. Strings in `code` are blanked so JSX-text matching sees only markup.
export function extract(source) {
  const strings = []
  let code = ''
  let line = 1
  let i = 0
  const n = source.length
  while (i < n) {
    const ch = source[i]
    const next = source[i + 1]
    if (ch === '/' && next === '/') {
      while (i < n && source[i] !== '\n') i++
      continue
    }
    if (ch === '/' && next === '*') {
      i += 2
      while (i < n && !(source[i] === '*' && source[i + 1] === '/')) {
        if (source[i] === '\n') { line++; code += '\n' }
        i++
      }
      i += 2
      continue
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      const startLine = line
      let body = ''
      i++
      while (i < n && source[i] !== ch) {
        if (source[i] === '\\') { body += source[i] + (source[i + 1] ?? ''); i += 2; continue }
        if (source[i] === '\n') line++
        body += source[i]
        i++
      }
      i++
      strings.push({ text: body, line: startLine })
      code += ch + ch
      continue
    }
    if (ch === '\n') line++
    code += ch
    i++
  }
  return { strings, code }
}

// Returns [{ line, label, text }] for every forbidden word in user-facing text.
export function findViolations(source) {
  const { strings, code } = extract(source)
  const out = []
  for (const s of strings) {
    for (const f of FORBIDDEN) if (f.re.test(s.text)) out.push({ line: s.line, label: f.label, text: s.text.trim().slice(0, 80) })
  }
  const jsx = /([>}])([^<>{}]+)(?=[<{])/g
  let m
  while ((m = jsx.exec(code))) {
    const text = m[2]
    if (!/[A-Za-z]/.test(text)) continue
    const line = code.slice(0, m.index).split('\n').length + (text.match(/^\s*\n/g) ? 0 : 0)
    for (const f of FORBIDDEN) if (f.re.test(text)) out.push({ line, label: f.label, text: text.trim().slice(0, 80) })
  }
  return out
}

// Plain-text files: every line counts except HTML comments.
export function findTextViolations(text) {
  const out = []
  const lines = text.replace(/<!--[\s\S]*?-->/g, (c) => c.replace(/[^\n]/g, ' ')).split('\n')
  lines.forEach((t, i) => {
    for (const f of FORBIDDEN) if (f.re.test(t)) out.push({ line: i + 1, label: f.label, text: t.trim().slice(0, 80) })
  })
  return out
}

const isTestFile = (p) => /\.(test|spec)\.[tj]sx?$/.test(p) || /(^|\/)test-setup\.[tj]s$/.test(p) || /(^|\/)__tests__\//.test(p)

function* walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) yield* walk(p)
    else if (/\.[tj]sx?$/.test(name) && !name.endsWith('.d.ts')) yield p
  }
}

function main() {
  const root = fileURLToPath(new URL('../src', import.meta.url))
  let failures = 0
  for (const file of walk(root)) {
    const rel = relative(root, file)
    if (isTestFile(rel)) continue
    for (const v of findViolations(readFileSync(file, 'utf8'))) {
      failures++
      console.error(`src/${rel}:${v.line}: forbidden word "${v.label}" in user-facing text: ${v.text}`)
    }
  }
  for (const f of ['index.html', 'public/manifest.json']) {
    for (const v of findTextViolations(readFileSync(fileURLToPath(new URL(`../${f}`, import.meta.url)), 'utf8'))) {
      failures++
      console.error(`${f}:${v.line}: forbidden word "${v.label}": ${v.text}`)
    }
  }
  if (failures) {
    console.error(`\nlint:vocab: ${failures} violation(s)`)
    process.exit(1)
  }
  console.log('lint:vocab: clean')
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) main()
