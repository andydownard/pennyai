import { test, expect, type Page, type Request } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * Store Mode and the durable check-off queue (FIX_LIST row 29, Build requirement 7).
 *
 * "I'm at the store" on Home opens Store Mode. A tap anywhere on a row checks it off. A check-off
 * made when the request fails (a dead zone, with the browser still saying online) is kept in
 * IndexedDB: a reload in the store still shows it, and it is sent once the request goes through.
 */

type Item = { id: number; name: string; checked: boolean }

async function itemNamed(page: Page, name: string): Promise<Item> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  const item = ((await res.json()) as Item[]).find(i => i.name === name)
  expect(item, `${name} is on the list`).toBeTruthy()
  return item!
}

const isToggle = (req: Request) => req.method() === 'PATCH' && /\/api\/list\/\d+\/toggle$/.test(req.url())
const row = (page: Page, name: string) => page.locator(`button[data-name="${name}"]`)

test.describe('Store Mode', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
    // Two items, so checking one does not finish the list.
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Bananas', department: 'Produce' })
    await page.reload({ waitUntil: 'domcontentloaded' })
  })

  test('opens from Home, and a tap anywhere on a row checks it off', async ({ page }) => {
    await page.getByRole('button', { name: "I'm at the store" }).click()
    await expect(page.getByRole('heading', { name: 'At the store' })).toBeVisible()
    await expect(page).toHaveURL(/\/store$/)

    const [asked] = await Promise.all([page.waitForRequest(isToggle), row(page, 'Milk').click()])
    expect(asked.postDataJSON()).toMatchObject({ checked: true, op_id: expect.any(String), user_id: expect.any(String), household_id: expect.any(Number) })
    await expect(row(page, 'Milk')).toHaveAttribute('aria-pressed', 'true')
    await expect.poll(async () => (await itemNamed(page, 'Milk')).checked).toBe(true)

    await page.getByRole('button', { name: 'Done shopping' }).click()
    await expect(page).toHaveURL(/\/receipts$/)
  })

  test('a check-off in a dead zone survives a reload and syncs when the request goes through', async ({ page }) => {
    await page.getByRole('button', { name: "I'm at the store" }).click()
    await expect(row(page, 'Milk')).toBeVisible()

    // The browser says online, but every check-off request fails.
    await page.route('**/api/list/*/toggle', route => route.abort('internetdisconnected'))
    await row(page, 'Milk').click()
    await expect(page.getByText('Offline. 1 change waiting to sync.')).toBeVisible()
    expect((await itemNamed(page, 'Milk')).checked).toBe(false)

    // A reload in the store keeps the change (IndexedDB), still unsent.
    await page.reload({ waitUntil: 'domcontentloaded' })
    await expect(row(page, 'Milk')).toHaveAttribute('aria-pressed', 'true', { timeout: 10_000 })
    expect((await itemNamed(page, 'Milk')).checked).toBe(false)

    // Signal is back: the queued change goes out once, and only the server's answer clears it.
    await page.unroute('**/api/list/*/toggle')
    await page.evaluate(() => window.dispatchEvent(new Event('online')))
    await expect(page.getByText('All changes synced.')).toBeVisible({ timeout: 20_000 })
    expect((await itemNamed(page, 'Milk')).checked).toBe(true)
  })
})
