import { test, expect, type Page } from '@playwright/test'
import { login, homeInput } from './helpers'

/**
 * Snap your receipt.
 *
 * The Receipts screen has its own Snap button. It must open the camera picker and send
 * the photo as a receipt. A picker that is cancelled must leave nothing armed: the next
 * photo for the list is a list photo, never a receipt.
 *
 * POST /api/list/parse is stubbed because the test server has no model behind it. Each
 * stubbed call is recorded so the tests can count them and read what was asked for.
 */

type ParseCall = { text: string; images: number; is_receipt?: boolean }

const RECEIPT_REPLY = "I couldn't match any receipt items to your list. You might have already checked them off!"
const DONE_SHOPPING_REPLY = "Nice trip! Snap your receipt and I'll check off what you got."

const SAVED_RECEIPT = {
  id: 1, image_hash: 'h1', items_found: 3, items_matched: 2, store_name: 'Corner Market',
  transaction_date: '2026-11-20', total_cents: 1234, status: 'processed', swaps_verified: 0,
  created_at: '2026-11-20T10:00:00Z',
}

/** Answer POST /api/list/parse the way the server does, and record every call. */
async function stubParse(page: Page): Promise<ParseCall[]> {
  const calls: ParseCall[] = []
  await page.route('**/api/list/parse', async route => {
    const req = route.request()
    if (req.method() !== 'POST') return route.fallback()
    const body = req.postDataJSON() as { text?: string; images?: string[]; is_receipt?: boolean }
    calls.push({ text: body.text ?? '', images: body.images?.length ?? 0, is_receipt: body.is_receipt })
    const reply = body.is_receipt
      ? { items: [], skipped: [], checked: [], action: 'receipt_processed', message: RECEIPT_REPLY }
      : (body.text ?? '').includes('done shopping')
        ? { items: [], skipped: [], action: 'done_shopping', message: DONE_SHOPPING_REPLY }
        : { items: [], skipped: [], action: 'add', message: 'Photo read.' }
    return route.fulfill({ status: 201, json: reply })
  })
  return calls
}

/** One receipt on file, so the Receipts screen offers "Snap new receipt". Counts list fetches. */
async function stubReceiptOnFile(page: Page): Promise<{ loads: number }> {
  const seen = { loads: 0 }
  await page.route('**/api/receipts', route => { seen.loads++; return route.fulfill({ json: [SAVED_RECEIPT] }) })
  return seen
}

/** No receipt yet but swap credit waiting, so the Receipts screen offers "Snap your receipt". */
async function stubCreditAndNoReceipts(page: Page) {
  await page.route('**/api/receipts', route => route.fulfill({ json: [] }))
  await page.route('**/api/settings', async route => {
    if (route.request().method() !== 'GET') return route.fallback()
    const res = await route.fetch()
    const settings = await res.json()
    await route.fulfill({ status: res.status(), contentType: 'application/json', body: JSON.stringify({ ...settings, swap_credits_cents: 500 }) })
  })
}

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

/** Open the Receipts screen directly. */
async function openReceipts(page: Page) {
  await page.goto('/receipts', { waitUntil: 'domcontentloaded' })
}

/**
 * From now on a picker that opens is left unanswered, as if the user pressed Cancel: no file
 * and no change event. (A listener also keeps the browser from showing a real dialog.)
 */
function cancelEveryPicker(page: Page) {
  page.on('filechooser', () => {})
}

/** Tell Penny we are done shopping. She answers with a Snap receipt button. */
async function sayDoneShopping(page: Page, calls: ParseCall[]) {
  await homeInput(page).fill('done shopping')
  await page.getByRole('button', { name: 'Send message' }).click() // waits until it is enabled
  await expect.poll(() => calls.length).toBe(1)
}

/**
 * Choose a photo for the shopping list from the photo library. A list photo waits under
 * Penny's bar until it is sent. In receipt mode it would be posted at once, as a receipt.
 * Returns what the page then posted.
 */
async function addListPhoto(page: Page, calls: ParseCall[]): Promise<ParseCall[]> {
  const before = calls.length
  await page.getByLabel('Upload photos').setInputFiles(await tinyPng(page))
  const queued = page.getByRole('button', { name: 'Remove image 1' })
  await expect.poll(async () => calls.length > before || await queued.isVisible()).toBe(true)
  expect(calls.slice(before).filter(c => c.is_receipt), 'a list photo must never be posted as a receipt').toEqual([])
  await page.getByRole('button', { name: 'Send message' }).click()
  await expect.poll(() => calls.length).toBe(before + 1)
  return calls.slice(before)
}

// Playwright documents that page.route() does not see a request a service worker has
// intercepted, and the app's worker takes control of a page a moment after its first load.
// Blocking it keeps the stubs applying every time. The app works the same without it.
test.use({ serviceWorkers: 'block' })

test.describe('Snap your receipt', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('Snap new receipt on the Receipts screen opens the camera picker', async ({ page }) => {
    await stubReceiptOnFile(page)
    await openReceipts(page)
    const snap = page.getByRole('button', { name: 'Snap new receipt' })
    await expect(snap).toBeVisible()
    const [chooser] = await Promise.all([page.waitForEvent('filechooser', { timeout: 3000 }), snap.click()])
    expect(chooser.isMultiple()).toBe(false)
  })

  test('Snap your receipt, with swap credit waiting and no receipts yet, opens the camera picker', async ({ page }) => {
    await stubCreditAndNoReceipts(page)
    await openReceipts(page)
    const snap = page.getByRole('button', { name: 'Snap your receipt' })
    await expect(snap).toBeVisible()
    const [chooser] = await Promise.all([page.waitForEvent('filechooser', { timeout: 3000 }), snap.click()])
    expect(chooser.isMultiple()).toBe(false)
  })

  test('a photo chosen on the Receipts screen is posted once, as a receipt, and the screen says so', async ({ page }) => {
    const receipts = await stubReceiptOnFile(page)
    const calls = await stubParse(page)
    await openReceipts(page)
    await expect.poll(() => receipts.loads).toBe(1)

    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser', { timeout: 3000 }),
      page.getByRole('button', { name: /Snap/ }).click(),
    ])
    await chooser.setFiles(await tinyPng(page))

    await expect.poll(() => calls.length).toBe(1)
    expect(calls[0]).toMatchObject({ text: '', images: 1, is_receipt: true })
    // There is no Penny bar on this screen, so the answer comes as a message here...
    await expect(page.getByText(RECEIPT_REPLY)).toBeVisible()
    // ...and the list of receipts is read again.
    await expect.poll(() => receipts.loads).toBe(2)
    // One photo is one request, however long we wait for a second.
    await page.waitForTimeout(500)
    expect(calls).toHaveLength(1)
  })

  test('a cancelled picker on the Receipts screen does not turn the next list photo into a receipt', async ({ page }) => {
    await stubReceiptOnFile(page)
    const calls = await stubParse(page)
    await openReceipts(page)

    cancelEveryPicker(page)
    await page.getByRole('button', { name: /Snap/ }).click()
    await page.getByRole('button', { name: 'Back' }).click()
    await expect(homeInput(page)).toBeVisible()

    const posted = await addListPhoto(page, calls)
    expect(posted).toEqual([{ text: '', images: 1 }])
  })

  test('a cancelled picker from Penny\'s done-shopping prompt does not turn the next list photo into a receipt', async ({ page }) => {
    const calls = await stubParse(page)
    await sayDoneShopping(page, calls)

    cancelEveryPicker(page)
    await page.getByRole('button', { name: 'Snap receipt' }).click()

    const posted = await addListPhoto(page, calls)
    expect(posted).toEqual([{ text: '', images: 1 }])
  })

  test('Snap receipt in Penny\'s done-shopping prompt sends one receipt', async ({ page }) => {
    const calls = await stubParse(page)
    await sayDoneShopping(page, calls)

    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser', { timeout: 3000 }),
      page.getByRole('button', { name: 'Snap receipt' }).click(),
    ])
    await chooser.setFiles(await tinyPng(page))

    await expect.poll(() => calls.length).toBe(2)
    expect(calls[1]).toMatchObject({ text: '', images: 1, is_receipt: true })
    await page.waitForTimeout(500)
    expect(calls).toHaveLength(2)
  })
})
