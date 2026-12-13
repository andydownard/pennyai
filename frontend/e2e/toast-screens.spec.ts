import { test, expect, type Page } from '@playwright/test'
import { login, signOutViaMenu } from './helpers'

/**
 * Toasts on every signed-in screen.
 *
 * Errors and confirmations are raised through one toast. Home shows it in Penny's bar and
 * My Lists, Share & Earn, the Dashboard and Receipts draw it themselves. Profile, Settings,
 * Help and Balance (then Savings) drew nothing, so a failure there was invisible.
 *
 * A screen must show a toast once: a second copy on a screen that already draws its own is the
 * mistake the "once" tests below guard against.
 */

// Playwright's page.route() does not see a request a service worker has intercepted, and the
// app's worker takes control of a page a moment after its first load. Blocking it keeps the
// stubs applying every time. The app works the same without it.
test.use({ serviceWorkers: 'block' })

const SIGN_OUT_FAILED = "Couldn't sign out — check your connection and try again"

/** A toast, by its words: the floating message is role alert (errors) or role status. */
const toastsSaying = (page: Page, text: string) =>
  page.locator('[role="alert"], [role="status"]').filter({ hasText: text })

/** A real image the browser can decode, made by the browser. */
async function tinyPng(page: Page) {
  const dataUrl = await page.evaluate(() => {
    const canvas = document.createElement('canvas')
    canvas.width = 8
    canvas.height = 8
    return canvas.toDataURL('image/png')
  })
  return { name: 'photo.png', mimeType: 'image/png', buffer: Buffer.from(dataUrl.split(',')[1], 'base64') }
}

test.describe('Toasts show on the screens that drew none', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('Help: a bug report that fails says so', async ({ page }) => {
    await page.route('**/api/bug-report', route => route.fulfill({ status: 500, json: { error: 'The report was not saved.' } }))
    await page.goto('/help')
    await page.getByPlaceholder('Describe the issue you encountered...').fill('The list jumped')
    await page.getByRole('button', { name: 'Submit Report' }).click()
    await expect(page.getByRole('alert').filter({ hasText: 'The report was not saved.' })).toBeVisible()
  })

  for (const path of ['/profile', '/settings']) {
    test(`${path}: a sign-out that fails says so`, async ({ page }) => {
      await page.route('**/auth/logout', route => route.abort())
      await page.goto(path)
      await signOutViaMenu(page)
      await expect(page.getByRole('alert').filter({ hasText: SIGN_OUT_FAILED })).toBeVisible()
    })
  }

  test('Balance: a message raised a moment earlier is still there when the screen opens', async ({ page }) => {
    await page.route('**/auth/logout', route => route.abort())
    await signOutViaMenu(page) // fails on Home; Penny's bar says so
    await page.getByRole('button', { name: /^View savings/ }).click()
    await expect(page).toHaveURL(/\/earnings$/)
    await expect(page.getByText('Balance', { exact: true }).first()).toBeVisible() // the page title (was "Savings")
    await expect(page.getByRole('alert').filter({ hasText: SIGN_OUT_FAILED })).toBeVisible()
  })
})

test.describe('A toast shows once on the screens that already drew their own (guard)', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('My Lists', async ({ page }) => {
    const made = await page.request.post('/api/saved-lists', {
      data: { name: 'Weekly', items: [{ name: 'Milk', department: 'Dairy & Eggs', quantity: 1 }] },
    })
    expect(made.status()).toBe(201)
    await page.route('**/api/saved-lists/*/load', route => route.fulfill({ status: 500, json: { error: 'That list would not load.' } }))
    await page.goto('/saved-lists')
    await page.getByRole('button', { name: /Weekly/ }).click()
    await page.getByRole('button', { name: 'Load', exact: true }).click()
    await expect(toastsSaying(page, 'That list would not load.')).toHaveCount(1)
  })

  test('Share & Earn', async ({ page }) => {
    await page.route('**/api/list/share', route => route.fulfill({ status: 500, json: { error: 'no' } }))
    await page.goto('/share')
    await page.getByRole('button', { name: 'Share my list for 7 days' }).click()
    await expect(toastsSaying(page, 'Could not create share link')).toHaveCount(1)
  })

  test('Receipts', async ({ page }) => {
    const reply = 'Penny read your receipt.'
    await page.route('**/api/receipts', route => route.fulfill({
      json: [{
        id: 1, image_hash: 'h1', items_found: 3, items_matched: 2, store_name: 'Corner Market',
        transaction_date: '2026-11-20', total_cents: 1234, status: 'processed', swaps_verified: 0,
        created_at: '2026-11-20T10:00:00Z',
      }],
    }))
    await page.route('**/api/list/parse', route => route.fulfill({
      status: 201, json: { items: [], skipped: [], checked: [], action: 'receipt_processed', message: reply },
    }))
    await page.goto('/receipts')
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser', { timeout: 5_000 }),
      page.getByRole('button', { name: 'Snap new receipt' }).click(),
    ])
    await chooser.setFiles(await tinyPng(page))
    await expect(toastsSaying(page, reply)).toHaveCount(1)
  })
})
