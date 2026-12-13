import { test, expect, type Page, type Route } from '@playwright/test'
import { login, addItemViaAPI } from './helpers'

/**
 * A list that cannot load says so.
 *
 * fetchAPI answers null for a network error and a 5xx. The home screen used to read that as
 * "nothing on the list" and showed Penny's welcome to a household with a full list. It must say
 * "I couldn't load your list." and offer Try again; a refresh that fails must leave the list
 * that is already on screen alone.
 */

// Playwright documents that page.route() does not see a request a service worker has
// intercepted, and the app's worker takes control of a page a moment after its first load.
// Blocking it keeps the stub applying every time. The app works the same without it.
test.use({ serviceWorkers: 'block' })

/**
 * Answer GET /api/list with a 502 while `failing` is true, and count the requests it caught.
 * An exact path test: /api/list/swaps, /api/list/stream and a POST that adds an item are not
 * the list load and must go through.
 */
async function failListLoads(page: Page) {
  const stub = { failing: true, hits: 0 }
  await page.route(url => url.pathname === '/api/list', async (route: Route) => {
    if (route.request().method() !== 'GET' || !stub.failing) return route.fallback()
    stub.hits++
    return route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ error: 'Bad gateway' }) })
  })
  return stub
}

/** The failure message: a status block that says the list could not load. */
const failureAlert = (page: Page) => page.getByRole('alert').filter({ hasText: "couldn't load" })

test.describe('A list that cannot load', () => {
  test('says so, and Try again brings the list back', async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    const stub = await failListLoads(page)

    await page.reload({ waitUntil: 'domcontentloaded' })
    const alert = failureAlert(page)
    await expect(alert).toBeVisible({ timeout: 10_000 })
    await expect(alert).toContainText("I couldn't load your list.")
    await expect(alert.getByRole('button', { name: 'Try again' })).toBeVisible()
    expect(stub.hits).toBeGreaterThan(0)

    // Not Penny's welcome for a new list, and not the empty state for a returning shopper.
    await expect(page.getByText('Type what you need')).toHaveCount(0)
    await expect(page.getByText("Hey! I'm Penny", { exact: true })).toHaveCount(0)
    await expect(page.getByText('What can I add to your list?')).toHaveCount(0)
    await expect(page.getByText('Milk', { exact: true })).toHaveCount(0)

    stub.failing = false
    await alert.getByRole('button', { name: 'Try again' }).click()
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })
    await expect(failureAlert(page)).toHaveCount(0)
  })

  test('Try again that fails again shows the message again, never the empty state', async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    const stub = await failListLoads(page)

    await page.reload({ waitUntil: 'domcontentloaded' })
    const alert = failureAlert(page)
    await expect(alert).toBeVisible({ timeout: 10_000 })
    const before = stub.hits

    await alert.getByRole('button', { name: 'Try again' }).click()
    await expect.poll(() => stub.hits).toBeGreaterThan(before)
    await expect(failureAlert(page)).toBeVisible()
    await expect(page.getByText('Type what you need')).toHaveCount(0)
    await expect(page.getByText("Hey! I'm Penny", { exact: true })).toHaveCount(0)
  })

  test('a refresh that fails keeps the list that is on screen', async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await page.reload({ waitUntil: 'domcontentloaded' })
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })

    const stub = await failListLoads(page)
    // The app refreshes the list when the shopper comes back to it.
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await expect.poll(() => stub.hits).toBe(1)

    await expect(page.getByText('Milk', { exact: true })).toBeVisible()
    await expect(failureAlert(page)).toHaveCount(0)
  })

  test('an empty list that did load is Penny\'s welcome, not a failure', async ({ page }) => {
    await login(page)
    await expect(page.getByText("Hey! I'm Penny", { exact: true })).toBeVisible()
    await expect(failureAlert(page)).toHaveCount(0)
  })

  test('the message and Try again fit the screen at a 20px root font size', async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await failListLoads(page)
    await page.reload({ waitUntil: 'domcontentloaded' })
    const alert = failureAlert(page)
    await expect(alert).toBeVisible({ timeout: 10_000 })

    await page.addStyleTag({ content: 'html { font-size: 20px !important; }' })
    const tryAgain = alert.getByRole('button', { name: 'Try again' })
    await expect(tryAgain).toBeVisible()
    const width = page.viewportSize()!.width
    for (const box of [await alert.boundingBox(), await tryAgain.boundingBox()]) {
      expect(box).not.toBeNull()
      expect(box!.x).toBeGreaterThanOrEqual(0)
      expect(box!.x + box!.width).toBeLessThanOrEqual(width)
    }
    expect((await tryAgain.boundingBox())!.height).toBeGreaterThanOrEqual(44)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })
})
