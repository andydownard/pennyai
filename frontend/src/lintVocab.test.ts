import { describe, expect, it } from 'vitest'
import { findViolations } from '../scripts/lint-vocab.mjs'

const labels = (src: string) => findViolations(src).map((v) => v.label)

describe('lint-vocab', () => {
  it('flags each forbidden word in a string literal', () => {
    expect(labels(`const a = 'Ask our AI assistant'`)).toEqual(['AI assistant'])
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

  it('does not flag clean copy', () => {
    expect(findViolations(`const a = 'Penny added milk to your list'\n<p>Groflo</p>`)).toEqual([])
  })
})
