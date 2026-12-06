import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie, navigateTo } from './helpers'

/**
 * The clear button in Penny's "you're done" message.
 *
 * Penny types that message once, when the last item is checked, and its buttons stay in her
 * bar. If a household member adds an item afterwards, the button must still clear only what is
 * checked: it must never delete the new, unchecked item too.
 */

// Before the fix the label is "Clear all N items" (N as of the moment the message was typed).
const ANY_CLEAR_BUTTON = /^Clear (all \d+ items|checked items)$/

// page.route() does not see a request the app's service worker has intercepted.
test.use({ serviceWorkers: 'block' })

const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })

async function listNames(page: Page): Promise<string[]> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  expect(res.ok()).toBe(true)
  return ((await res.json()) as Array<{ name: string }>).map(i => i.name)
}

async function idOf(page: Page, name: string): Promise<number> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  const row = ((await res.json()) as Array<{ id: number; name: string }>).find(i => i.name === name)
  if (!row) throw new Error(`${name} is not on the list`)
  return row.id
}

/** Wait for the page's own list reload (from the server's list-update) that shows Bread so. */
function pageSeesBread(page: Page, checked: boolean) {
  return page.waitForResponse(async r => {
    if (new URL(r.url()).pathname !== '/api/list' || r.request().method() !== 'GET') return false
    const rows = (await r.json().catch(() => [])) as Array<{ name: string; checked: boolean }>
    return rows.some(i => i.name === 'Bread' && i.checked === checked)
  }, { timeout: 15_000 })
}

/**
 * A housemate adds Bread, and once this page shows it unchecked, checks it off; wait until this
 * page shows it checked. (Seen in one step, a new checked item would make Penny's done message,
 * with its buttons, be typed again about the new list.)
 */
async function housemateAddsCheckedBread(page: Page) {
  const unchecked = pageSeesBread(page, false)
  await addItemViaAPI(page, { name: 'Bread' })
  await unchecked
  const checked = pageSeesBread(page, true)
  const toggle = await page.request.patch(`/api/list/${await idOf(page, 'Bread')}/toggle`, {
    headers: { Cookie: `session=${await getSessionCookie(page)}`, 'Content-Type': 'application/json' },
    data: { checked: true },
  })
  expect(toggle.ok()).toBe(true)
  await checked
}

/** One item on the list, checked off in the UI so that Penny says the list is done. */
async function checkOffMilkInTheUI(page: Page) {
  await addItemViaAPI(page, { name: 'Milk' })
  await page.reload()
  await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })
  await page.getByRole('button', { name: 'Check off Milk' }).click()
  // She types the message letter by letter, and the buttons appear when she has finished.
  await expect(penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON })).toBeVisible({ timeout: 15_000 })
}

/** Click the clear button and wait for the clear request to be answered. */
async function clickClear(page: Page) {
  const [response] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === '/api/list/clear' && r.request().method() === 'POST'),
    penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON }).click(),
  ])
  expect(response.ok()).toBe(true)
  return response.request().url()
}

test.describe('Penny\'s done message: the clear button', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('an item a housemate adds after the list was done survives the clear button', async ({ page }) => {
    await checkOffMilkInTheUI(page)

    // A housemate adds Bread. Penny's message, and its button, stay as they were.
    await addItemViaAPI(page, { name: 'Bread' })
    await expect(page.getByText('Bread', { exact: true })).toBeVisible({ timeout: 15_000 })
    await expect(penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON })).toBeVisible()

    await clickClear(page)

    expect(await listNames(page)).toEqual(['Bread'])
  })

  test('with only checked items on the list, the button empties it', async ({ page }) => {
    await checkOffMilkInTheUI(page)
    await clickClear(page)
    expect(await listNames(page)).toEqual([])
  })

  test('the button clears checked items only: the request does not say all=true', async ({ page }) => {
    await checkOffMilkInTheUI(page)
    const url = new URL(await clickClear(page))
    expect(url.searchParams.has('all')).toBe(false)
  })

  test('the button says what it does: Clear checked items, never Clear all', async ({ page }) => {
    await checkOffMilkInTheUI(page)
    await expect(penny(page).getByRole('button', { name: 'Clear checked items' })).toBeVisible()
    await expect(penny(page).getByRole('button', { name: /^Clear all/ })).toHaveCount(0)
  })

  test('an item a housemate checks off after the list was done survives the clear button', async ({ page }) => {
    await checkOffMilkInTheUI(page)
    const milkId = await idOf(page, 'Milk')
    await housemateAddsCheckedBread(page)
    await expect(penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON })).toBeVisible()

    const [response] = await Promise.all([
      page.waitForResponse(r => new URL(r.url()).pathname === '/api/list/clear' && r.request().method() === 'POST'),
      penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON }).click(),
    ])
    expect(response.ok()).toBe(true)
    // The ids Penny's message was about: Milk only.
    expect(response.request().postDataJSON()).toEqual({ ids: [milkId] })
    expect(await listNames(page)).toEqual(['Bread'])
  })

  test('Save List then clear: an item a housemate checks off while the save runs survives', async ({ page }) => {
    await checkOffMilkInTheUI(page)
    const milkId = await idOf(page, 'Milk')
    await penny(page).getByRole('button', { name: 'Save List' }).click()
    await page.getByPlaceholder('List name (e.g. Weekly Groceries)').fill('Weekly')

    // Hold the save until the housemate's Bread is on the list and checked.
    let release: () => void = () => {}
    const held = new Promise<void>(res => { release = res })
    await page.route(url => url.pathname === '/api/saved-lists', async route => {
      if (route.request().method() !== 'POST') return route.fallback()
      await held
      return route.fallback()
    })
    const clearReq = page.waitForRequest(r => new URL(r.url()).pathname === '/api/list/clear' && r.method() === 'POST')
    await page.getByRole('button', { name: 'Save', exact: true }).click()
    await housemateAddsCheckedBread(page)
    release()

    const request = await clearReq
    expect(request.postDataJSON()).toEqual({ ids: [milkId] })
    await expect.poll(() => listNames(page)).toEqual(['Bread'])
  })

})

/**
 * The done message's buttons stay in Penny's bar after a housemate adds an item. They are not a
 * question, so chimes still show over them: the shopper's own confirmations, a housemate's trip,
 * and the check-off chimes.
 */
test.describe('chimes over the done message\'s buttons', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  /** Done, then a housemate adds Bread (unchecked): the done buttons stay in the bar. */
  async function doneThenHousemateAdds(page: Page, item: { name: string; department?: string | (() => Promise<string>) }) {
    await checkOffMilkInTheUI(page)
    const department = typeof item.department === 'function' ? await item.department() : item.department
    // The page's own reload (from the server's list-update) that brings the item.
    const seen = page.waitForResponse(async r => {
      if (new URL(r.url()).pathname !== '/api/list' || r.request().method() !== 'GET') return false
      const rows = (await r.json().catch(() => [])) as Array<{ name: string }>
      return rows.some(i => i.name === item.name)
    }, { timeout: 15_000 })
    await addItemViaAPI(page, { name: item.name, department })
    await seen
    if (department) await openDepartment(page, department)
    await expect(penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON })).toBeVisible()
  }

  /** Open a department if it is folded (a done one folds 600 ms after its last check). */
  async function openDepartment(page: Page, department: string) {
    const header = page.getByRole('button', { name: new RegExp(`^${department.replace(/[.*+?^${}()|[\]\\&]/g, '\\$&')}, \\d+ of \\d+ items checked$`) })
    await expect(header).toBeVisible({ timeout: 15_000 })
    await page.waitForTimeout(700) // let a pending fold land first
    if (await header.getAttribute('aria-expanded') !== 'true') await header.click()
    await expect(header).toHaveAttribute('aria-expanded', 'true')
  }

  test('"Marked Milk as urgent!" shows', async ({ page }) => {
    // Bread joins Milk's department, so that department is no longer done and Milk's row shows.
    const cookie = `session=${await getSessionCookie(page)}`
    await doneThenHousemateAdds(page, { name: 'Bread', department: () => departmentOfMilk(page, cookie) })
    await page.getByRole('button', { name: 'Edit Milk', exact: true }).click()
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await sheet.getByRole('combobox', { name: 'Priority' }).selectOption('urgent')
    await expect(penny(page).getByText('Marked Milk as urgent!', { exact: true }).first()).toBeVisible({ timeout: 5000 })
  })

  async function departmentOfMilk(page: Page, cookie: string): Promise<string> {
    const rows = (await (await page.request.get('/api/list', { headers: { Cookie: cookie } })).json()) as Array<{ name: string; department: string }>
    return rows.find(i => i.name === 'Milk')!.department
  }

  test('a housemate\'s trip chime shows', async ({ page }) => {
    let trips: unknown[] = []
    await page.route(url => url.pathname === '/api/trips', route =>
      route.request().method() === 'GET' ? route.fulfill({ status: 200, json: trips }) : route.fallback())
    await doneThenHousemateAdds(page, { name: 'Bread' })
    const today = await page.evaluate(() => {
      const d = new Date()
      return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0')
    })
    trips = [{ id: 1, user_id: 2, user_name: 'Sam', trip_date: today, trip_time: '', time_label: '', is_mine: false, created_at: '' }]
    // Coming back home reloads the trips.
    await navigateTo(page, 'Profile')
    await navigateTo(page, 'Shopping List')
    // (The day word is not checked here: formatTripTime rounds today's noon to "tomorrow".)
    await expect(penny(page).getByText(/^Sam is heading to the store /).first()).toBeVisible({ timeout: 10_000 })
  })

  test('a check-off chime shows', async ({ page }) => {
    await page.addInitScript(() => { Math.random = () => 0 }) // every chance chime fires
    await page.route(url => url.pathname === '/api/penny/quote' && url.searchParams.get('context') === 'chime', route =>
      route.fulfill({ status: 200, json: { quote: 'Chime test quote' } }))
    await doneThenHousemateAdds(page, { name: 'Bread', department: 'Bakery' })
    await addItemViaAPI(page, { name: 'Rolls', department: 'Bakery' })
    await expect(page.getByRole('button', { name: 'Check off Rolls', exact: true })).toBeVisible({ timeout: 15_000 })
    await expect(penny(page).getByRole('button', { name: ANY_CLEAR_BUTTON })).toBeVisible()
    await page.getByRole('button', { name: 'Check off Bread', exact: true }).click()
    await expect(penny(page).getByText('Chime test quote', { exact: true }).first()).toBeVisible({ timeout: 5000 })
  })
})

