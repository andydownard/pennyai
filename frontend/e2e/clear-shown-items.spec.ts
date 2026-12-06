import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * "Clear my list" in Penny's chat. Penny counts the list when she asks, and her buttons stay in
 * her bar. If a housemate adds an item before the tap, the tap must clear only the items Penny
 * counted: the new item stays.
 */

// page.route() does not see a request the app's service worker has intercepted.
test.use({ serviceWorkers: 'block' })

const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })

async function listNames(page: Page): Promise<string[]> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  expect(res.ok()).toBe(true)
  return ((await res.json()) as Array<{ name: string }>).map(i => i.name).sort()
}

/** Ask Penny to clear the list; the parse reply is stubbed so no model is called. */
async function askPennyToClear(page: Page) {
  await page.route(url => url.pathname === '/api/list/parse', route =>
    route.fulfill({ status: 201, json: { action: 'clear', message: '', items: [], skipped: [], added: 0 } }))
  const textarea = page.getByRole('textbox', { name: 'Add items or tell Penny anything' })
  await textarea.fill('clear my list')
  await textarea.press('Enter')
}

async function tap(page: Page, name: string) {
  const [response] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === '/api/list/clear' && r.request().method() === 'POST'),
    penny(page).getByRole('button', { name }).click(),
  ])
  expect(response.ok()).toBe(true)
  return response.request()
}

test.describe('Penny\'s clear buttons clear only the items she counted', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('"Yes, clear all" keeps an item a housemate added after Penny asked', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk' })
    await addItemViaAPI(page, { name: 'Eggs' })
    await page.reload()
    await expect(page.getByText('Eggs', { exact: true })).toBeVisible({ timeout: 10_000 })

    await askPennyToClear(page)
    const button = penny(page).getByRole('button', { name: 'Yes, clear all 2 items' })
    await expect(button).toBeVisible({ timeout: 15_000 })

    await addItemViaAPI(page, { name: 'Bread' })
    await expect(page.getByText('Bread', { exact: true })).toBeVisible({ timeout: 15_000 })

    const request = await tap(page, 'Yes, clear all 2 items')
    expect(new URL(request.url()).searchParams.get('all')).toBe('true')
    expect((request.postDataJSON() as { ids: number[] }).ids).toHaveLength(2)

    expect(await listNames(page)).toEqual(['Bread'])
    await expect(page.getByText('Bread', { exact: true })).toBeVisible()
  })

  test('"Clear entire list" keeps an item a housemate added after Penny asked', async ({ page }) => {
    // A rise in the checked count, including the first list load with Milk checked, makes Penny
    // chime in 30% of the time (Math.random() < 0.3). A chime no longer wipes her question (the
    // last test pins that); pinning Math.random above 0.3 keeps this test about the ids alone.
    await page.addInitScript(() => { Math.random = () => 0.5 })
    await addItemViaAPI(page, { name: 'Milk' })
    await addItemViaAPI(page, { name: 'Eggs' })
    // Check Milk off through the API, not the UI, so the test has no check-off click.
    const cookie = `session=${await getSessionCookie(page)}`
    const listRes = await page.request.get('/api/list', { headers: { Cookie: cookie } })
    const milk = ((await listRes.json()) as Array<{ id: number; name: string }>).find(i => i.name === 'Milk')
    const toggle = await page.request.patch(`/api/list/${milk!.id}/toggle`, { headers: { Cookie: cookie } })
    expect(toggle.ok()).toBe(true)
    await page.reload()
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })

    await askPennyToClear(page)
    await expect(penny(page).getByRole('button', { name: 'Clear entire list (2 items)' })).toBeVisible({ timeout: 15_000 })

    await addItemViaAPI(page, { name: 'Bread' })
    await expect(page.getByText('Bread', { exact: true })).toBeVisible({ timeout: 15_000 })

    await tap(page, 'Clear entire list (2 items)')
    expect(await listNames(page)).toEqual(['Bread'])
  })

  test('a check-off chime does not wipe the buttons of Penny\'s clear question', async ({ page }) => {
    // Every chance chime fires (Math.random() < 0.3), so the first load with Milk checked asks for
    // a chime quote. The quote is held until Penny's question and its buttons are in her bar.
    await page.addInitScript(() => { Math.random = () => 0 })
    let release: () => void = () => {}
    const held = new Promise<void>(res => { release = res })
    let chimeAsked = false
    await page.route(url => url.pathname === '/api/penny/quote' && url.searchParams.get('context') === 'chime', async route => {
      chimeAsked = true
      await held
      return route.fulfill({ status: 200, json: { quote: 'Chime test quote' } })
    })
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
    const cookie = `session=${await getSessionCookie(page)}`
    const listRes = await page.request.get('/api/list', { headers: { Cookie: cookie } })
    const milk = ((await listRes.json()) as Array<{ id: number; name: string }>).find(i => i.name === 'Milk')
    expect((await page.request.patch(`/api/list/${milk!.id}/toggle`, { headers: { Cookie: cookie } })).ok()).toBe(true)
    chimeAsked = false // only the chime of the load below counts
    await page.reload()
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })
    await expect.poll(() => chimeAsked, { timeout: 10_000 }).toBe(true)

    await askPennyToClear(page)
    const button = penny(page).getByRole('button', { name: 'Clear entire list (2 items)' })
    await expect(button).toBeVisible({ timeout: 15_000 })

    const answered = page.waitForResponse(r => new URL(r.url()).pathname === '/api/penny/quote')
    release()
    await answered
    // Long enough for a chime to be typed out (25 ms a letter) if it were going to be.
    await page.waitForTimeout(1500)
    await expect(button).toBeVisible()
    await expect(penny(page).getByRole('button', { name: 'Cancel' })).toBeVisible()
    await expect(penny(page).getByText('Chime test quote')).toHaveCount(0)

    // The question still works.
    await tap(page, 'Clear entire list (2 items)')
    expect(await listNames(page)).toEqual([])
  })
})

