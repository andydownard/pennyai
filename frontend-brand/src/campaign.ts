// Words for the deal (campaign) page. The server works out every amount and
// count (GET /brand/statement?deal_id=N); these only write them for the brand.
import { formatCents, formatChange } from './money'
import { countText } from './counts'

// One line of the statement: one money event and what it did to the brand's
// funds (change_cents). The server builds the lines.
export interface StatementLine {
  kind: 'deposit' | 'accepted' | 'paid' | 'released'
  acceptance_id?: number
  created_at: string
  fee_cents: number
  held_cents: number
  paid_cents: number
  released_cents: number
  late?: boolean
  owed?: boolean // a payment the brand's deposits do not cover yet
  change_cents: number
}

export interface StatementRow {
  event: string
  note: string
  change: string
  tone: 'credit' | 'debit' | 'none'
}

const EVENTS: Record<StatementLine['kind'], string> = {
  deposit: 'Deposit',
  accepted: 'Swap accepted',
  paid: 'Rebate paid',
  released: 'Hold released',
}

// statementRow writes one line as a statement row: the event, a note that
// names the acceptance and its amounts, and the signed change to funds. A
// payment the brand's deposits do not cover yet is "owed": its shopper is
// paid once they do.
export function statementRow(l: StatementLine): StatementRow {
  const parts: string[] = []
  const paid = l.owed ? 'due' : 'paid'
  if (l.kind === 'accepted') {
    parts.push(`${formatCents(l.fee_cents)} fee`, `${formatCents(l.held_cents)} held`)
  } else if (l.kind === 'paid' && l.late) {
    parts.push(`${formatCents(l.paid_cents)} ${paid} from your funds after the deadline`)
  } else if (l.kind === 'paid') {
    parts.push(`${formatCents(l.paid_cents)} ${paid} from ${formatCents(l.held_cents)} held`)
    if (l.released_cents > 0) parts.push(`${formatCents(l.released_cents)} released`)
  } else if (l.kind === 'released') {
    parts.push('No matching receipt by the deadline', `${formatCents(l.released_cents)} released`)
  }
  if (l.kind === 'paid' && l.owed) parts.push('Shopper paid once your funds cover it')
  if (parts.length > 0 && l.acceptance_id) parts.unshift(`#${l.acceptance_id}`)
  const note = parts.join(' · ')
  const tone = l.change_cents > 0 ? 'credit' : l.change_cents < 0 ? 'debit' : 'none'
  const event = l.kind === 'paid' && l.owed ? 'Rebate owed' : EVENTS[l.kind]
  return { event, note, change: formatChange(l.change_cents), tone }
}

// formatWhen writes a line's date as "Dec 12, 10:42 AM" in the brand's time,
// or '' when it cannot be read.
export function formatWhen(iso: string): string {
  const d = new Date(iso)
  if (isNaN(d.getTime())) return ''
  return d.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })
}

// billingLine is how the deal is billed, from the server's swap fee and the
// rebate cap one swap holds now.
export function billingLine(swapFeeCents: number, holdCapCents: number): string {
  return `You pay ${formatCents(swapFeeCents)} when a shopper swaps, even if they don't buy. ` +
    `We hold up to ${formatCents(holdCapCents)} until the receipt deadline. ` +
    'We pay only verified rebates and return the rest.'
}

export type BannerTone = 'success' | 'neutral' | 'info' | 'warning' | 'error'

export interface Banner {
  tone: BannerTone
  title: string
  body: string
}

// A deposit made from the deal page: confirming until the server says that
// deposit is credited (GET /brand/deposit-status), slow once that takes long.
export interface DepositState {
  dealId: number
  key: string
  status: 'confirming' | 'slow' | 'received'
  amountCents?: number
}

// paymentNotice is the notice for a deposit just made, beside the deal's own
// notice (it never hides a warning). "Payment received" only once the server
// has confirmed that deposit.
export function paymentNotice(d: DepositState | null): Banner | null {
  if (!d) return null
  if (d.status === 'received') {
    return {
      tone: 'success',
      title: 'Payment received.',
      body: d.amountCents ? `${formatCents(d.amountCents)} added to your funds.` : 'Your funds are updated.',
    }
  }
  return {
    tone: 'info',
    title: 'Confirming your payment.',
    body: d.status === 'slow'
      ? 'This is taking longer than usual. Your funds update here once it clears.'
      : 'Your funds update here once it clears.',
  }
}

// campaignBanner is the deal's own notice, or null when the deal is live with
// nothing to say: review first; then a used-up budget, which pauses the deal
// and which Resume alone would not fix; then the brand's own pause; then new
// swaps paused for funds.
export function campaignBanner(s: {
  status: string
  reviewNote?: string
  pausedForFunds: boolean
  outOfBudget: boolean
  oneSwapCents: number
}): Banner | null {
  if (s.status === 'pending_review') {
    return {
      tone: 'info',
      title: 'We are reviewing your swap.',
      body: 'It goes live once we approve it. If we do not, your funds stay in your account. Nothing to do now.',
    }
  }
  if (s.status === 'rejected') {
    return {
      tone: 'error',
      title: 'We did not approve this swap.',
      body: `Your funds stay in your account.${s.reviewNote ? ` Our note: ${s.reviewNote}` : ''}`,
    }
  }
  if (s.outOfBudget) {
    return {
      tone: 'warning',
      title: 'New swaps are paused.',
      body: `This deal has used its budget. Raise the budget below${s.status === 'paused' ? ', then resume' : ' to restart'}.`,
    }
  }
  if (s.status === 'paused') {
    return { tone: 'neutral', title: 'New swaps are paused.', body: 'Shoppers who already swapped still get paid.' }
  }
  if (s.pausedForFunds) {
    return {
      tone: 'warning',
      title: 'New swaps are paused.',
      body: `Left to spend is below ${formatCents(s.oneSwapCents)}, one fee plus one hold. Add funds to restart.`,
    }
  }
  return null
}

// The deal's results as the server sends them: null is a count under five
// shoppers that it withheld. proven counts purchases a receipt proved, paid
// counts rebates the brand's deposits cover; a proof can wait for its payment.
export interface Results {
  accepted: number | null
  proven: number | null
  paid: number | null
  cost_per_proven_cents: number | null
}

export type ResultFigures =
  | { waiting: string }
  | { accepted: string; proven: string; provenShare: string; paid: string; costPerProven: string }

// resultFigures writes the results, or the line to show until there are any.
export function resultFigures(r: Results): ResultFigures {
  if (r.accepted === 0) return { waiting: 'Results show here once shoppers accept your swap.' }
  if (r.accepted === null) return { waiting: 'Results show here once 5 shoppers accept your swap.' }
  return {
    accepted: String(r.accepted),
    proven: countText(r.proven),
    provenShare: r.proven === null ? '' : `(${Math.round((r.proven / r.accepted) * 100)}%)`,
    paid: countText(r.paid),
    costPerProven: r.cost_per_proven_cents !== null ? formatCents(r.cost_per_proven_cents)
      : r.proven === 0 ? 'None yet' : 'Fewer than 5',
  }
}

// The deal fields the shopper's swap card shows.
export interface PreviewDeal {
  offer_brand: string
  offer_product: string
  offer_size?: string
  competitor_product: string
  competitor_size?: string
  offer_price_cents?: number
  competitor_price_cents?: number
}

// formatReceiptBy writes a receipt deadline as the shopper's card does: "Sat,
// Dec 19", with the time when it is under two days away; '' when there is no
// usable date.
export function formatReceiptBy(iso: string | undefined, now: Date = new Date()): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (isNaN(d.getTime())) return ''
  const day = d.toLocaleDateString('en-US', { weekday: 'short', month: 'short', day: 'numeric' })
  if (d.getTime() - now.getTime() >= 48 * 3600 * 1000) return day
  return `${day} at ${d.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })}`
}

// swapPreview writes the swap card a shopper sees for this deal, in the
// shopper app's words: the sponsor, the product, what it replaces, the price
// line (with the deadline a shopper who swaps now is given, receiptBy) and
// the answer to "Why this?".
export function swapPreview(d: PreviewDeal, holdCapCents: number, receiptBy?: string, now: Date = new Date()) {
  const list = (parts: (string | false | undefined)[]) => parts.filter(Boolean).join(', ')
  const offerPrice = d.offer_price_cents ?? 0
  const competitorPrice = d.competitor_price_cents ?? 0
  const by = formatReceiptBy(receiptBy, now)
  return {
    sponsor: `Sponsored · ${d.offer_brand}`,
    name: list([`${d.offer_brand} ${d.offer_product}`, d.offer_size]),
    instead: `Instead of ${list([d.competitor_product, d.competitor_size, competitorPrice > 0 && formatCents(competitorPrice)])}`,
    price: [
      offerPrice > 0 && `Pay ${formatCents(offerPrice)} at the store.`,
      holdCapCents > 0 && `Up to ${formatCents(holdCapCents)} back after Penny checks your receipt.`,
      holdCapCents > 0 && by && `Add it by ${by}.`,
    ].filter(Boolean).join(' '),
    why: `${d.competitor_product} is on your list. ${d.offer_brand} pays Groflo when you swap. Brands never see your name or your list.`,
  }
}
