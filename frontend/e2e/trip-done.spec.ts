import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * Finishing a shopping trip.
 *
 * The summary used to ask GET /api/trips whether this was the first trip and read a field the
 * answer does not have, so every trip was announced as the first, with confetti. Nothing the
 * app has can say a trip is the first, so none is: the summary says "Nice work!" every time.
 */

const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })
const summary = (page: Page) => page.getByRole('dialog', { name: 'Trip summary' })
/** The falling pieces of Confetti.tsx. */
const confetti = (page: Page) => page.locator('[style*="confetti-fall"]')

const cookie = async (page: Page) => ({ Cookie: `session=${await getSessionCookie(page)}` })

/** Today as the page's own clock reads it: the Done button shows for a trip dated today. */
async function localToday(page: Page): Promise<string> {
  return page.evaluate(() => {
    const d = new Date()
    return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
  })
}

/** A trip for today with no time: in progress all day (the body handleSetTrip sends). */
async function startTripToday(page: Page) {
  const res = await page.request.post('/api/trips', {
    data: { trip_date: await localToday(page), trip_time: '', time_label: '' },
    headers: await cookie(page),
  })
  expect(res.ok()).toBe(true)
}

async function listItems(page: Page): Promise<Array<{ id: number; name: string }>> {
  const res = await page.request.get('/api/list', { headers: await cookie(page) })
  expect(res.ok()).toBe(true)
  return res.json()
}

const listNames = async (page: Page) => (await listItems(page)).map(i => i.name)

async function checkOffViaAPI(page: Page, name: string) {
  const item = (await listItems(page)).find(i => i.name === name)
  expect(item, `${name} is on the list`).toBeTruthy()
  const res = await page.request.patch(`/api/list/${item!.id}/toggle`, { headers: await cookie(page) })
  expect(res.ok()).toBe(true)
}

/**
 * Milk checked, Eggs not, and a trip going today. Set up through the API, so nothing in the UI has
 * completed the list: any confetti seen afterwards came from the trip.
 */
async function shoppingNow(page: Page) {
  await addItemViaAPI(page, { name: 'Milk' })
  await addItemViaAPI(page, { name: 'Eggs' })
  await checkOffViaAPI(page, 'Milk')
  await startTripToday(page)
  await page.reload()
  await expect(page.getByText('Shopping now!')).toBeVisible({ timeout: 10_000 })
}

/** Tap Done and wait for the summary, then let anything the tap started finish. */
async function tapDone(page: Page) {
  await page.getByRole('button', { name: 'Done', exact: true }).click()
  await expect(summary(page)).toBeVisible()
  await page.waitForTimeout(600)
}

test.describe('Trip summary', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('the first trip says Nice work!, never First trip complete!', async ({ page }) => {
    await shoppingNow(page)
    await tapDone(page)
    await expect(summary(page).getByText('Nice work!')).toBeVisible()
    await expect(summary(page).getByText('First trip complete!')).toHaveCount(0)
  })

  test('a second trip says the same', async ({ page }) => {
    await shoppingNow(page)
    await tapDone(page)
    await expect(summary(page).getByText('Nice work!')).toBeVisible()
    await summary(page).getByRole('button', { name: 'Clear checked & finish' }).click()
    await expect(summary(page)).toHaveCount(0)

    await startTripToday(page)
    await page.reload()
    await expect(page.getByText('Shopping now!')).toBeVisible({ timeout: 10_000 })
    await tapDone(page)
    await expect(summary(page).getByText('Nice work!')).toBeVisible()
    await expect(summary(page).getByText('First trip complete!')).toHaveCount(0)
  })

  test('tapping Done sends no GET /api/trips', async ({ page }) => {
    await shoppingNow(page)
    const reads: string[] = []
    page.on('request', r => {
      if (new URL(r.url()).pathname === '/api/trips' && r.method() === 'GET') reads.push(r.url())
    })
    await tapDone(page)
    expect(reads).toEqual([])
  })

  test('after Clear checked & finish Penny says Trip complete — great job!, and no confetti falls', async ({ page }) => {
    await shoppingNow(page)
    await tapDone(page)
    await summary(page).getByRole('button', { name: 'Clear checked & finish' }).click()
    await expect(summary(page)).toHaveCount(0)
    await expect(penny(page)).toContainText('Trip complete — great job!')
    // Counted once, not polled: the confetti of a first trip would fall for five seconds and
    // then be gone, and a retrying check would wait for that.
    expect(await confetti(page).count()).toBe(0)
  })

  test('a save that fails keeps the trip and the list, says so in the summary, and the next tap finishes', async ({ page }) => {
    await shoppingNow(page)
    let failSaves = true
    await page.route('**/api/saved-lists', route => {
      if (failSaves && route.request().method() === 'POST') return route.fulfill({ status: 500, json: { error: 'no' } })
      return route.fallback()
    })
    await tapDone(page)
    await summary(page).getByRole('button', { name: 'Clear checked & finish' }).click()

    // The summary stays, and says what happened where the person is looking.
    await expect(summary(page).getByRole('alert')).toHaveText("I couldn't save your trip. Try again?")
    await expect(summary(page).getByRole('button', { name: 'Clear checked & finish' })).toBeEnabled()
    // Nothing was cleared, and the trip was not cancelled.
    expect((await listNames(page)).sort()).toEqual(['Eggs', 'Milk'])
    const trips = await (await page.request.get('/api/trips', { headers: await cookie(page) })).json()
    expect(trips).toHaveLength(1)

    failSaves = false
    await summary(page).getByRole('button', { name: 'Clear checked & finish' }).click()
    await expect(summary(page)).toHaveCount(0)
    await expect(penny(page)).toContainText('Trip complete — great job!')
    expect(await listNames(page)).toEqual(['Eggs'])
    await expect(page.getByText('Shopping now!')).toHaveCount(0)
  })

  test('with nothing checked, Finish trip ends the trip the same way', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk' })
    await startTripToday(page)
    await page.reload()
    await expect(page.getByText('Shopping now!')).toBeVisible({ timeout: 10_000 })
    await tapDone(page)
    await expect(summary(page).getByText('Nice work!')).toBeVisible()
    await summary(page).getByRole('button', { name: 'Finish trip' }).click()
    await expect(summary(page)).toHaveCount(0)
    await expect(penny(page)).toContainText('Trip complete — great job!')
    expect(await confetti(page).count()).toBe(0)
    await expect(page.getByText('Shopping now!')).toHaveCount(0)
  })

  test('the title holds on one line at 375px wide with a 20px root font', async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 667 })
    await shoppingNow(page)
    await page.evaluate(() => { document.documentElement.style.fontSize = '20px' })
    await tapDone(page)
    const title = summary(page).getByText('Nice work!')
    await expect(title).toBeVisible()
    // One client rect per line of text: a title that wraps has two.
    const lines = await title.evaluate(el => {
      const range = document.createRange()
      range.selectNodeContents(el)
      return range.getClientRects().length
    })
    expect(lines).toBe(1)
    const box = await summary(page).boundingBox()
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(375)
  })
})

// One interruption at a time on Home (owner decision, prototype v2): finishing
// the list is said in Penny's line. No confetti, no overlay.
test.describe('List completion is Penny\'s line only', () => {
  test('checking off the last item shows no confetti and no overlay', async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Milk' })
    await page.reload()
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })
    await page.getByRole('button', { name: 'Check off Milk' }).click()
    await expect(page.getByRole('button', { name: 'Clear checked items' })).toBeVisible({ timeout: 10_000 })
    expect(await confetti(page).count()).toBe(0)
    await expect(page.getByText("You're done!", { exact: false })).toHaveCount(0)
  })
})
