// Money in the brand portal: a typed amount is read exactly or refused, and
// cents are written as dollars.
import { describe, it, expect } from 'vitest'
import { parseDollarsToCents, tidyDollars, formatCents, formatChange } from './money'

describe('parseDollarsToCents', () => {
  it('reads thousands separators as thousands, never as a stop: 100,000.00 is $100,000', () => {
    // parseFloat('100,000.00') is 100, which would charge or budget $100.
    expect(parseDollarsToCents('100,000.00')).toBe(10_000_000)
    expect(parseDollarsToCents('$100,000.00')).toBe(10_000_000)
    expect(parseDollarsToCents('1,250,000.5')).toBe(125_000_050)
    expect(parseDollarsToCents('1,250')).toBe(125_000)
  })

  it('reads plain dollars and cents, with or without the dollar sign and spaces', () => {
    expect(parseDollarsToCents('1250')).toBe(125_000)
    expect(parseDollarsToCents('1250.5')).toBe(125_050)
    expect(parseDollarsToCents('  $ 50.00 ')).toBe(5_000)
    expect(parseDollarsToCents('0')).toBe(0)
  })

  it('counts cents exactly where floating point would not', () => {
    // 19.99 * 100 is 1998.9999999999998 and 0.29 * 100 is 28.999999999999996.
    expect(parseDollarsToCents('19.99')).toBe(1999)
    expect(parseDollarsToCents('0.29')).toBe(29)
    expect(parseDollarsToCents('1.10')).toBe(110)
  })

  it('refuses an amount that could mean two things', () => {
    for (const typed of [
      '1,25', // a European 1.25, or a typo for 125?
      '1,0000', // a misplaced thousands comma
      '100,00.00',
      '1000,000',
      '1,25,000', // lakh grouping
      '12.345', // a third decimal place is not a cent
      '1.2.3',
      '50.',
      '.50',
    ]) {
      expect(parseDollarsToCents(typed), typed).toBeNull()
    }
  })

  it('refuses anything that is not a plain positive amount', () => {
    for (const typed of ['', '   ', '$', 'abc', '1e3', '-50', '+50', '$$50', '50$', '1 000', '0x10', 'Infinity', 'NaN']) {
      expect(parseDollarsToCents(typed), typed).toBeNull()
    }
  })

  it('refuses an amount too large to count in whole cents', () => {
    expect(parseDollarsToCents('100000000000000000')).toBeNull()
  })
})

describe('tidyDollars', () => {
  it('rewrites a valid amount as plain dollars and cents', () => {
    expect(tidyDollars('1,250.5')).toBe('1250.50')
    expect(tidyDollars('$100,000')).toBe('100000.00')
    expect(tidyDollars('19.9')).toBe('19.90')
  })

  it('leaves an amount it cannot read exactly as typed, so the brand can fix it', () => {
    expect(tidyDollars('12.345')).toBe('12.345')
    expect(tidyDollars('1,25')).toBe('1,25')
    expect(tidyDollars('')).toBe('')
  })
})

describe('formatCents and formatChange', () => {
  it('writes dollars with thousands and a minus sign', () => {
    expect(formatCents(0)).toBe('$0.00')
    expect(formatCents(150)).toBe('$1.50')
    expect(formatCents(125000)).toBe('$1,250.00')
    expect(formatCents(-350)).toBe('−$3.50')
  })

  it('signs a change to funds', () => {
    expect(formatChange(100)).toBe('+$1.00')
    expect(formatChange(-550)).toBe('−$5.50')
    expect(formatChange(0)).toBe('$0.00')
  })
})
