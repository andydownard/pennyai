import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * PANEL-C (owner decisions 7 and 8, 2026-12-05).
 *
 * C2, revised by FIX_LIST 46 (lane swap-ux): on any accept Penny says what
 * comes next, "Swapped to Brand. Take a photo of your receipt to get up to $X
 * back." Nothing is celebrated: no first-swap line, no share card.
 *
 * A8: an Earnings row whose swap ended shows "Ended" and the caption, which
 * wraps and is not cut off at 375 px wide with a 20 px root font.
 *
 * The server answers are stubbed (the Go suite covers the server side), so no
 * deal needs seeding and no model is called.
 */

// page.route() does not see a request the app's service worker has intercepted.
test.use({ serviceWorkers: 'block' })

const FF_LINE = 'Nice swap! Snap your receipt within 24 hours to get your rebate.'
const ACCEPT_LINE = 'Swapped to Acme. Take a photo of your receipt to get up to $5.00 back.'
const CAPTION = "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."

const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })

async function offerSwapOnMilk(page: Page, dealType: string, acceptBody: Record<string, unknown>) {
  await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  const milk = ((await res.json()) as Array<{ id: number; name: string }>).find(i => i.name === 'Milk')!
  await page.route(url => url.pathname === '/api/list/swaps', route => route.fulfill({
    json: [{
      deal_id: 4242, item_id: milk.id, offer_brand: 'Acme', offer_product: 'Organic Milk', competitor_product: 'milk',
      discount_cents: 500, offer_price_cents: 500, original_price_cents: 500, offer_size: '', original_size: '',
      offer_unit_price: '', original_unit_price: '', savings_percent: 0, why_bullets: null, deal_type: dealType,
    }],
  }))
  await page.route(url => url.pathname === '/api/list/parse', route => route.fulfill({
    status: 201, json: { items: [], skipped: [], added: 0, action: 'swap_accepted', ...acceptBody },
  }))
  await page.reload({ waitUntil: 'domcontentloaded' })
  // "Sponsored · Acme" shows first; the card opens on tap (FIX_LIST 13).
  const chip = page.getByRole('button', { name: 'Show the sponsored swap from Acme' })
  await expect(chip).toBeVisible({ timeout: 15_000 })
  await chip.click()
  const accept = page.getByRole('button', { name: 'Swap to Acme Organic Milk' })
  await expect(accept).toBeVisible({ timeout: 5_000 })
  return accept
}

test.describe('swap accept line', () => {
  test.beforeEach(async ({ page }) => { await login(page) })

  test('first fully_free swap: the receipt line is typed last and nothing celebrates', async ({ page }) => {
    const accept = await offerSwapOnMilk(page, 'fully_free', { message: FF_LINE, penny_line: FF_LINE })
    await accept.click()
    await expect(penny(page)).toContainText(ACCEPT_LINE, { timeout: 10_000 })
    // Nothing types over it afterwards.
    await page.waitForTimeout(2500)
    await expect(penny(page)).toContainText(ACCEPT_LINE)
    await expect(penny(page)).not.toContainText('Your first swap')
  })

  test('other deal types say the same receipt line, never the server\'s savings text', async ({ page }) => {
    const accept = await offerSwapOnMilk(page, 'sku_swap', { message: 'Swapped! You save $5.00. ($5.00 total saved!)', swap_credits_cents: 500 })
    await accept.click()
    await expect(penny(page)).toContainText(ACCEPT_LINE, { timeout: 10_000 })
    await expect(penny(page)).not.toContainText('Swapped!')
    await expect(penny(page)).not.toContainText('saved')
  })
})

test.describe('Earnings: an ended rebate', () => {
  test('375 px wide, 20 px root: badge and caption fit and wrap; no upload', async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 812 })
    await login(page)
    await page.route(url => url.pathname === '/api/earnings', route => route.fulfill({
      json: {
        transactions: [
          {
            id: 1, offer_brand: 'Acme', offer_product: 'Organic Milk', competitor_product: 'milk', original_item_name: 'milk',
            amount_cents: 500, status: 'ended', created_at: '2026-12-03T10:00:00Z', attachment_path: '',
            verified_amount_cents: 0, verified_at: '', deal_type: 'fully_free',
          },
        ],
        total_cents: 0, pending_cents: 0, paid_cents: 0, display_amount: '$0.00',
      },
    }))
    await page.goto('/earnings', { waitUntil: 'domcontentloaded' })
    await page.addStyleTag({ content: 'html { font-size: 20px !important; }' })

    const caption = page.getByText(CAPTION, { exact: true })
    await expect(caption).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText('Ended', { exact: true })).toBeVisible()
    await expect(page.getByText('No rebate', { exact: true })).toHaveClass(/sr-only/)
    await expect(page.getByRole('button', { name: /Upload receipt/ })).toHaveCount(0)

    // Nothing runs off the side, and the caption wraps without clipping.
    const fit = await page.evaluate(() => {
      const cap = document.querySelector('[data-ended-caption]') as HTMLElement
      const amt = document.querySelector('[data-ended-amount]') as HTMLElement
      const lineHeight = parseFloat(getComputedStyle(cap).lineHeight) || parseFloat(getComputedStyle(cap).fontSize) * 1.2
      const c = cap.getBoundingClientRect()
      const a = amt.getBoundingClientRect()
      return {
        rootPx: parseFloat(getComputedStyle(document.documentElement).fontSize),
        pageOverflow: document.documentElement.scrollWidth - window.innerWidth,
        capRight: c.right, capLeft: c.left, amtRight: a.right,
        capClipped: cap.scrollWidth > cap.clientWidth + 1 || cap.scrollHeight > cap.clientHeight + 1,
        capLines: Math.round(c.height / lineHeight),
      }
    })
    expect(fit.rootPx).toBe(20)
    expect(fit.pageOverflow).toBeLessThanOrEqual(0)
    expect(fit.capLeft).toBeGreaterThanOrEqual(0)
    expect(fit.capRight).toBeLessThanOrEqual(375)
    expect(fit.amtRight).toBeLessThanOrEqual(375)
    expect(fit.capClipped).toBe(false)
    expect(fit.capLines).toBeGreaterThan(1)
    await page.screenshot({ path: test.info().outputPath('earnings-ended-375-20px.png'), fullPage: true })
  })
})
