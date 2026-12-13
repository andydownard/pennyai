import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { findViolations, findTextViolations } from '../scripts/lint-vocab.mjs'

const labels = (src: string) => findViolations(src).map((v) => v.label)

describe('lint-vocab', () => {
  it('flags each forbidden word in a string literal', () => {
    expect(labels(`const a = 'Ask our AI assistant'`)).toEqual(['AI', 'assistant'])
    expect(labels(`const a = "Meet the chatbot"`)).toEqual(['chatbot'])
    expect(labels('const a = `Hi, I am a bot`')).toEqual(['bot'])
    expect(labels(`const a = 'Welcome to Thriftly'`)).toEqual(['Thriftly'])
    expect(labels(`const a = 'visit thrift.ly today'`)).toEqual(['thrift.ly'])
  })

  it('flags family and families, the household words the brand forbids', () => {
    expect(labels(`const a = 'Share with your family'`)).toEqual(['family'])
    expect(labels(`<p>Families love Groflo</p>`)).toEqual(['families'])
    expect(findViolations(`const familyId = 1; const a = 'familyName'`)).toEqual([])
  })

  it('flags JSX text and reports the line', () => {
    const v = findViolations(`const x = (\n  <p>\n    Chat with our Bot\n  </p>\n)`)
    expect(v).toHaveLength(1)
    expect(v[0].label).toBe('bot')
    expect(v[0].line).toBe(2)
  })

  it('flags forbidden words in a template literal and a JSX attribute string', () => {
    expect(labels('const a = `Thriftly ${n}`')).toEqual(['Thriftly'])
    expect(labels(`<img alt="Thriftly logo" />`)).toEqual(['Thriftly'])
  })

  it('ignores line and block comments', () => {
    expect(findViolations(`// formerly Thriftly, a chatbot\nconst a = 1`)).toEqual([])
    expect(findViolations(`/* the bot\n   AI assistant */ const a = 1`)).toEqual([])
    expect(findViolations(`<div>{/* chatbot */}</div>`)).toEqual([])
  })

  it('does not mistake // inside a string for a comment', () => {
    expect(labels(`const u = 'https://x.test'; const a = 'Thriftly'`)).toEqual(['Thriftly'])
  })

  it('matches bot as a whole word only', () => {
    expect(findViolations(`const a = 'Robot arm, bottle, both, abbot'`)).toEqual([])
    expect(findViolations(`const bot = 1; const chatbotLike = 2`)).toEqual([])
  })

  it('leaves legacy storage keys alone', () => {
    expect(findViolations(`const k = 'thriftly_first_swap'`)).toEqual([])
  })

  it('flags AI as a word, and Penny AI, but not words that contain ai', () => {
    expect(labels(`const a = 'Try Penny AI'`)).toEqual(['AI'])
    expect(labels(`<span>Penny AI</span>`)).toEqual(['AI'])
    expect(findViolations(`const a = 'Said, aisle, email, AIRPORT'`)).toEqual([])
  })

  it('flags cart and carts, including a contraction, but not words that contain cart', () => {
    expect(labels(`const a = "Cart's filling up nicely!"`)).toEqual(['cart'])
    expect(labels(`<p>Your carts</p>`)).toEqual(['cart'])
    expect(findViolations(`const a = 'cartoon, carton of eggs'`)).toEqual([])
  })

  it('flags assistant', () => {
    expect(labels(`const a = 'Your shopping assistant'`)).toEqual(['assistant'])
  })

  it('checks plain text such as index.html and the manifest, skipping HTML comments', () => {
    const v = findTextViolations('<meta content="Your AI Shopping Assistant" />\n<!-- AI cart -->\n"description": "a cart"')
    expect(v.map((x) => [x.line, x.label])).toEqual([[1, 'AI'], [1, 'assistant'], [3, 'cart']])
  })

  it('index.html and manifest.json are clean', () => {
    for (const f of ['index.html', 'public/manifest.json']) {
      expect(findTextViolations(readFileSync(join(__dirname, '..', f), 'utf8'))).toEqual([])
    }
  })

  it('does not flag clean copy', () => {
    expect(findViolations(`const a = 'Penny added milk to your list'\n<p>Groflo</p>`)).toEqual([])
  })
})
