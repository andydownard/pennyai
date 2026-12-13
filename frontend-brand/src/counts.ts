// Words for counts the server may withhold. Every shopper count a brand sees
// has the five-shopper floor on the server: null means fewer than 5 different
// shoppers are behind it, and so does a rate that would reveal one.

export function countText(n: number | null): string {
  return n === null ? 'Fewer than 5' : String(n)
}

export function rateText(n: number | null): string {
  return n === null ? 'Fewer than 5 shoppers' : `${n}%`
}
