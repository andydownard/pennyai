import { test, expect, type Page } from '@playwright/test'

// The brand portal, served by the same Go server at /brand/ from static-brand/. The CI e2e job
// builds it before Playwright runs; locally these tests skip until it is built:
//   cd frontend-brand && npm ci && npm run build
test.beforeEach(async ({ request }) => {
  const res = await request.get('/brand/')
  const built = res.ok() && (await res.text()).includes('id="root"')
  if (process.env.CI) expect(built, 'the e2e job builds static-brand/ before Playwright').toBe(true)
  else test.skip(!built, 'brand portal not built (static-brand/)')
})

// The one price, as the ledger charges it (decision 2026-12-13).
const BILLING = '$1.50 when a shopper accepts your swap, plus their rebate, held from your funds and paid only after their receipt proves the purchase. Unused holds come back to you.'

test('the landing page states the one price the ledger charges, and no other', async ({ page }) => {
  await page.goto('/brand/')
  await expect(page.getByText(BILLING)).toBeVisible()
  await expect(page.locator('body')).not.toContainText(/\$1\.00|\$2\.50|premium/i)
})

/** Open the signed-in portal's menu (phone width) and go to a screen. */
async function goTo(page: Page, screen: string) {
  const menu = page.getByRole('button', { name: 'Menu' })
  await expect(menu).toHaveAttribute('aria-expanded', 'false')
  await menu.click()
  await expect(menu).toHaveAttribute('aria-expanded', 'true')
  await page.getByRole('button', { name: screen, exact: true }).click()
}

// Regression: QA pass 2026-12-13. Each form label sat beside its field without naming it, so a
// screen reader read a placeholder, a value ("1.50") or nothing ("Competitor Size"), and the
// phone menu button had no name.
test('a brand signs up, creates a deal and opens billing, finding each field by its label', async ({ page }) => {
  await page.goto('/brand/')
  await page.getByRole('button', { name: 'Get Started' }).first().click()
  await page.getByLabel('Company Name').fill('Label Test Foods')
  await page.getByLabel('Email').fill(`labels-${Date.now()}@example.com`)
  await page.getByLabel('Password').fill('a long enough password')
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible({ timeout: 10_000 })

  await goTo(page, 'Deals')
  await page.getByRole('button', { name: /New Deal|Create First Deal/ }).first().click()
  await expect(page.getByText(BILLING)).toBeVisible()
  await page.getByLabel('Competitor Product').fill('Heinz Ketchup')
  await page.getByLabel('Deal Type').selectOption('sku_swap')
  await page.getByLabel('Your Brand').fill('Label Test Foods')
  await page.getByLabel('Your Product').fill('Classic Ketchup')
  await page.getByLabel('Competitor Size').fill('20 oz')
  await page.getByLabel('Discount per swap ($)').fill('2.25')
  await page.getByLabel('Total Budget ($)').fill('50')
  await page.getByRole('button', { name: 'Create Deal' }).click()
  await expect(page.getByText('In Review').first()).toBeVisible({ timeout: 10_000 })

  await goTo(page, 'Billing')
  await expect(page.getByRole('heading', { name: 'Billing' })).toBeVisible()
  await page.getByRole('button', { name: 'Add Funds' }).first().click()
  await expect(page.getByLabel('Deposit Amount ($)')).toHaveValue('100')
  await expect(page.getByText(BILLING)).toBeVisible()
})
