// Earnings rows show a real date. PostgreSQL timestamps arrive as RFC 3339 with a
// zone ("2026-11-05T12:00:00.123456Z"); appending "Z" to that made every row read
// "Invalid Date". Rows written by the old SQLite code are zone-less
// ("2026-11-03 10:00:00", UTC) and must keep working.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen } from '@testing-library/react'

vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), fetchAPI: vi.fn(), fetchAction: vi.fn() }))
vi.mock('./BrandLogo', () => ({ BrandLogo: () => null }))
vi.mock('./PennyAvatar', () => ({ PennyAvatar: () => null }))

import { fetchAPI } from '../api'
import { EarningsScreen } from './EarningsScreen'

const tx = (id: number, createdAt: string) => ({
  id, offer_brand: 'Kroger', offer_product: 'eggs', competitor_product: '', original_item_name: 'eggs',
  amount_cents: 40, status: 'pending', created_at: createdAt, attachment_path: '',
})

function load(transactions: unknown[]) {
  vi.mocked(fetchAPI).mockResolvedValue({
    transactions, total_cents: 40, pending_cents: 40, paid_cents: 0,
  } as never)
  render(<EarningsScreen onBack={vi.fn()} />)
}

// The browser's locale decides the order ("Nov 5, 2026" or "5 Nov 2026"); month, day and year must all be there.
const dated = (month: string, day: number, year: number) =>
  new RegExp(`(${month}\\s+${day},?\\s+${year})|(${day}\\s+${month}\\.?,?\\s+${year})`)

describe('EarningsScreen dates', () => {
  beforeEach(() => vi.mocked(fetchAPI).mockReset())
  afterEach(() => vi.unstubAllEnvs())

  it('shows the date of an RFC 3339 timestamp with a Z, fractional seconds and all', async () => {
    load([tx(1, '2026-11-05T12:00:00.123456Z')])
    expect(await screen.findByText(dated('Nov', 5, 2026))).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/Invalid Date/)
  })

  it('shows the date of an RFC 3339 timestamp with a numeric offset', async () => {
    load([tx(1, '2026-11-05T12:00:00+00:00')])
    expect(await screen.findByText(dated('Nov', 5, 2026))).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/Invalid Date/)
  })

  it('shows the date of the text form a cast column gives ("... +00")', async () => {
    load([tx(1, '2026-11-05 12:00:00.123456+00')])
    expect(await screen.findByText(dated('Nov', 5, 2026))).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/Invalid Date/)
  })

  it('still shows the date of a legacy zone-less timestamp', async () => {
    load([tx(1, '2026-11-03 10:00:00')])
    expect(await screen.findByText(dated('Nov', 3, 2026))).toBeInTheDocument()
  })

  it('reads a zone-less timestamp as UTC, whatever the browser would assume', async () => {
    // Pin a zone west of UTC so the test bites on any machine (CI runs in UTC, where both
    // readings agree): 02:00 UTC on Nov 3 is still Nov 2 in Los Angeles, and a browser that
    // reads a zone-less string as local time would show Nov 3.
    vi.stubEnv('TZ', 'America/Los_Angeles')
    const show = (d: Date) => d.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' })
    const asUtc = show(new Date('2026-11-03T02:00:00Z'))
    expect(show(new Date('2026-11-03 02:00:00'))).not.toBe(asUtc) // the premise: the two readings differ here
    load([tx(1, '2026-11-03 02:00:00')])
    expect(await screen.findByText(asUtc)).toBeInTheDocument()
  })

  it.each(['not a date', '', '2026-13-45 99:99:99'])('shows no "Invalid Date" for a timestamp of %j', async garbage => {
    load([tx(1, garbage)])
    expect(await screen.findByText('Kroger eggs')).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/Invalid Date|NaN/)
  })

  it('shows every row its own date', async () => {
    load([tx(1, '2026-11-05T12:00:00.5Z'), tx(2, '2026-10-30T12:00:00Z'), tx(3, 'junk')])
    expect(await screen.findByText(dated('Nov', 5, 2026))).toBeInTheDocument()
    expect(screen.getByText(dated('Oct', 30, 2026))).toBeInTheDocument()
    expect(screen.getAllByText('Kroger eggs')).toHaveLength(3)
    expect(document.body.textContent).not.toMatch(/Invalid Date/)
  })
})
