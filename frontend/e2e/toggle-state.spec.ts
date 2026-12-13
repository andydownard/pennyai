import { test, expect, type Page, type Request } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * Check-off says which state it wants.
 *
 * PATCH /api/list/{id}/toggle used to flip whatever was stored, so a retry, a replay after a
 * housemate's tap, or two taps at once undid each other ("Did you get milk?"). The app now sends
 * {"checked": bool} and shows what the server answers; so does urgent ({"urgent": bool}). The
 * server takes the body since L26; with no body it still flips, for older clients.
 */

type Item = { id: number; name: string; checked: boolean; urgent: boolean }

async function listItems(page: Page): Promise<Item[]> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  expect(res.status()).toBe(200)
  return res.json()
}

async function itemNamed(page: Page, name: string): Promise<Item> {
  const item = (await listItems(page)).find(i => i.name === name)
  expect(item, `${name} is on the list`).toBeTruthy()
  return item!
}

const isToggle = (req: Request) => req.method() === 'PATCH' && /\/api\/list\/\d+\/toggle$/.test(req.url())

test.describe('Check-off names its state', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('asking for checked twice leaves the item checked; asking for unchecked twice leaves it unchecked', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    const milk = await itemNamed(page, 'Milk')
    const headers = { Cookie: `session=${await getSessionCookie(page)}` }

    for (let i = 0; i < 2; i++) {
      const res = await page.request.patch(`/api/list/${milk.id}/toggle`, { headers, data: { checked: true } })
      expect(res.status()).toBe(200)
      expect((await res.json()).checked).toBe(true)
    }
    expect((await itemNamed(page, 'Milk')).checked).toBe(true)

    for (let i = 0; i < 2; i++) {
      const res = await page.request.patch(`/api/list/${milk.id}/toggle`, { headers, data: { checked: false } })
      expect(res.status()).toBe(200)
      expect((await res.json()).checked).toBe(false)
    }
    expect((await itemNamed(page, 'Milk')).checked).toBe(false)
  })

  test('asking for urgent twice leaves the item urgent', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Yogurt', department: 'Dairy & Eggs' })
    const yogurt = await itemNamed(page, 'Yogurt')
    const headers = { Cookie: `session=${await getSessionCookie(page)}` }
    for (let i = 0; i < 2; i++) {
      const res = await page.request.patch(`/api/list/${yogurt.id}/urgent`, { headers, data: { urgent: true } })
      expect(res.status()).toBe(200)
      expect((await res.json()).urgent).toBe(true)
    }
    expect((await itemNamed(page, 'Yogurt')).urgent).toBe(true)
  })

  test('tapping Check off and Uncheck in the app sends the state it wants', async ({ page }) => {
    // Two items, so checking Milk does not finish the list and raise the done overlay.
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
    await page.reload({ waitUntil: 'domcontentloaded' })
    const check = page.getByRole('button', { name: 'Check off Milk' })
    await expect(check).toBeVisible({ timeout: 10_000 })

    const [asked] = await Promise.all([page.waitForRequest(isToggle), check.click()])
    // Build req 7: each check-off is an op with an id, the check version and its account and household.
    expect(asked.postDataJSON()).toMatchObject({ checked: true, op_id: expect.any(String), version: expect.any(Number) })
    const uncheck = page.getByRole('button', { name: 'Uncheck Milk' })
    await expect(uncheck).toBeVisible()
    await expect.poll(async () => (await itemNamed(page, 'Milk')).checked).toBe(true)

    const [askedAgain] = await Promise.all([page.waitForRequest(isToggle), uncheck.click()])
    expect(askedAgain.postDataJSON()).toMatchObject({ checked: false, op_id: expect.any(String) })
    await expect.poll(async () => (await itemNamed(page, 'Milk')).checked).toBe(false)
  })

  test("a check-off made offline is replayed as a state, so a housemate's tap is not undone", async ({ page, playwright, baseURL }) => {
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
    await page.reload({ waitUntil: 'domcontentloaded' })
    const check = page.getByRole('button', { name: 'Check off Milk' })
    await expect(check).toBeVisible({ timeout: 10_000 })
    const milk = await itemNamed(page, 'Milk')

    // The housemate acts from outside the browser (a request context is not taken offline with
    // the page), while this phone is offline and has not heard.
    const housemate = await playwright.request.newContext({
      baseURL,
      extraHTTPHeaders: { Cookie: `session=${await getSessionCookie(page)}` },
    })
    try {
      await page.context().setOffline(true)
      await expect.poll(() => page.evaluate(() => navigator.onLine)).toBe(false)
      const theirs = await housemate.patch(`/api/list/${milk.id}/toggle`, { data: { checked: true } })
      expect((await theirs.json()).checked).toBe(true)

      // This phone still shows Milk unchecked, so the shopper checks it off: the app queues "checked".
      await check.click()
      await expect(page.getByText('Offline. 1 change waiting to sync.')).toBeVisible()

      const replay = page.waitForRequest(isToggle)
      await page.context().setOffline(false)
      const sent = await replay
      expect(sent.postDataJSON()).toMatchObject({ checked: true })
      await (await sent.response())?.finished()

      // Replaying "checked" on an item that is already checked changes nothing. A blind flip would
      // have unchecked it.
      expect((await itemNamed(page, 'Milk')).checked).toBe(true)
    } finally {
      await housemate.dispose()
    }
  })
})
