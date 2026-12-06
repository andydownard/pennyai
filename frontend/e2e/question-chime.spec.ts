import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie, homeInput } from './helpers'

/**
 * A check-off chime must not wipe Penny's name question. If it did, its Skip button would be gone
 * while name mode stayed on, and the shopper's next message would be saved as their name.
 */

// page.route() does not see a request the app's service worker has intercepted.
test.use({ serviceWorkers: 'block' })

const ASK = 'By the way, what should I call you?'
const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })

/** Penny's parse is stubbed (no model in tests): the stub adds the item for real and answers as a parse would. */
async function stubParse(page: Page) {
  await page.route(url => url.pathname === '/api/list/parse', async route => {
    const { text } = route.request().postDataJSON() as { text: string }
    const res = await page.request.post('/api/list', {
      data: { name: text, department: 'Other' },
      headers: { Cookie: `session=${await getSessionCookie(page)}` },
    })
    const item = await res.json()
    await route.fulfill({ status: 201, json: { action: 'add', items: [item], skipped: [], added: 1, message: '' } })
  })
}

test('a check-off chime does not wipe Penny\'s name question', async ({ page }) => {
  // Every chance chime fires (Math.random() < 0.3).
  await page.addInitScript(() => { Math.random = () => 0 })
  let chimeAsked = false
  await page.route(url => url.pathname === '/api/penny/quote' && url.searchParams.get('context') === 'chime', route => {
    chimeAsked = true
    return route.fulfill({ status: 200, json: { quote: 'Chime test quote' } })
  })

  // A first-time shopper with no name. Two items share a department, so checking one off is
  // neither a finished department nor a finished list: it is the chance chime.
  await login(page)
  await stubParse(page)
  await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
  await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
  await page.reload({ waitUntil: 'domcontentloaded' })
  await expect(page.getByRole('button', { name: 'Check off Milk', exact: true })).toBeVisible({ timeout: 10_000 })

  await homeInput(page).fill('Bananas')
  await homeInput(page).press('Enter')
  await expect(penny(page).getByText(ASK).first()).toBeVisible({ timeout: 10_000 })
  const skip = penny(page).getByRole('button', { name: 'Skip', exact: true })
  await expect(skip).toBeVisible()

  await page.getByRole('button', { name: 'Check off Milk', exact: true }).click()
  await expect.poll(() => chimeAsked, { timeout: 10_000 }).toBe(true)
  // Long enough for a chime to be typed out (25 ms a letter) if it were going to be.
  await page.waitForTimeout(1500)
  await expect(skip).toBeVisible()
  await expect(penny(page).getByText('Chime test quote')).toHaveCount(0)

  // The question still works: Skip ends name mode, and the next message is groceries.
  await skip.click()
  await expect(penny(page).getByText('No worries! Just keep adding items.').first()).toBeVisible({ timeout: 10_000 })
  await homeInput(page).fill('Bread')
  await homeInput(page).press('Enter')
  await expect(page.getByText('Bread', { exact: true }).first()).toBeVisible({ timeout: 10_000 })
})
