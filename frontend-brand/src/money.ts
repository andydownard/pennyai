// parseDollarsToCents reads a typed dollar amount exactly, or returns null.
// It accepts "1250", "1250.5", "1,250.50" and "$100,000.00" (commas only as
// thousands groups, at most two decimals). Anything else, such as "1,25",
// "12.345", "1e3" or "", is null: an amount is never silently read as a
// shorter number the way parseFloat("100,000.00") reads 100.
export function parseDollarsToCents(input: string): number | null {
  const s = input.trim().replace(/^\$\s*/, '')
  if (!/^(\d{1,3}(,\d{3})+|\d+)(\.\d{1,2})?$/.test(s)) return null
  const [whole, frac = ''] = s.replace(/,/g, '').split('.')
  const cents = Number(whole) * 100 + Number((frac + '00').slice(0, 2))
  return Number.isSafeInteger(cents) ? cents : null
}

// tidyDollars rewrites a valid amount as plain dollars and cents ("1250.00")
// and leaves anything it cannot read exactly as typed, so the brand can fix it.
export function tidyDollars(input: string): string {
  const cents = parseDollarsToCents(input)
  return cents === null ? input : (cents / 100).toFixed(2)
}

export const DOLLARS_HINT = 'Enter an amount like 1250.00'

// formatCents writes cents as dollars, "$1,250.00", with a minus sign when
// negative ("−$3.50"), as a brand's funds can be while it owes.
export function formatCents(cents: number): string {
  const dollars = (Math.abs(cents) / 100).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
  return `${cents < 0 ? '−' : ''}$${dollars}`
}

// formatChange writes a change to the brand's funds with its sign: "+$1.00",
// "−$5.50", and "$0.00" for none.
export function formatChange(cents: number): string {
  return cents > 0 ? `+${formatCents(cents)}` : formatCents(cents)
}
