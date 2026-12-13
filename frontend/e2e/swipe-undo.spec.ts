// G28: swipe-delete is deferred. Swiping a row past 80px hides it and Penny says "Removed {item}."
// with an Undo button. The DELETE waits 5 seconds; Undo cancels it. Never POST /api/list/restore.
import { test, expect, type Page, type Request } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie, navigateTo } from './helpers'

// Owner decision 2026-12-05: 5 seconds. Keep in step with UNDO_WINDOW_MS in useListState.ts.
const UNDO_WINDOW_MS = 5_000

function penny(page: Page) {
  return page.getByRole('region', { name: 'Penny' })
}

// Record every DELETE of a list item and every restore call this page makes.
function watchRequests(page: Page) {
  const deletes: string[] = []
  const restores: string[] = []
  page.on('request', (req: Request) => {
    const path = new URL(req.url()).pathname
    if (req.method() === 'DELETE' && /^\/api\/list\/\d+$/.test(path)) deletes.push(path)
    if (path.startsWith('/api/list/restore')) restores.push(path)
  })
  return { deletes, restores }
}

// Drag a row left past the delete threshold with touch events (the row listens for touch).
async function swipeLeft(page: Page, label: string) {
  const row = page.getByRole('button', { name: `Edit ${label}`, exact: true }).locator('xpath=..')
  await expect(row).toBeVisible()
  await row.evaluate(async (el) => {
    // A frame between events, as a real finger gives: the row reads its drag distance from state.
    const frame = () => new Promise(res => requestAnimationFrame(() => setTimeout(res, 0)))
    const r = el.getBoundingClientRect()
    const y = r.top + r.height / 2
    const x0 = r.left + r.width - 20
    const touch = (x: number) => new Touch({ identifier: 1, target: el, clientX: x, clientY: y })
    const fire = (type: string, x: number, active: boolean) => {
      const t = touch(x)
      el.dispatchEvent(new TouchEvent(type, {
        bubbles: true, cancelable: true,
        touches: active ? [t] : [], targetTouches: active ? [t] : [], changedTouches: [t],
      }))
    }
    fire('touchstart', x0, true)
    await frame()
    for (const dx of [15, 40, 70, 100, 120]) { fire('touchmove', x0 - dx, true); await frame() }
    fire('touchend', x0 - 120, false)
    await frame()
  })
}

async function itemIds(page: Page): Promise<Array<{ id: number; name: string }>> {
  const session = await getSessionCookie(page)
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${session}` } })
  return (await res.json()) as Array<{ id: number; name: string }>
}

async function setup(page: Page, items: Array<{ name: string; brand?: string }>) {
  await login(page)
  for (const it of items) await addItemViaAPI(page, it)
  // POST /api/list leaves the brand to Penny; set it the way an edit does.
  const session = await getSessionCookie(page)
  for (const row of await itemIds(page)) {
    const brand = items.find(i => i.name === row.name)?.brand
    if (brand) await page.request.patch(`/api/list/${row.id}`, { data: { brand }, headers: { Cookie: `session=${session}` } })
  }
  await page.reload()
  // The row shows the brand first unless the name already holds it.
  for (const it of items) {
    const label = it.brand ? `${it.brand} ${it.name}` : it.name
    await expect(page.getByRole('button', { name: `Edit ${label}`, exact: true })).toBeVisible({ timeout: 10_000 })
  }
}

test.describe('Swipe delete with Undo (G28)', () => {
  test('Undo inside the window keeps the same item: zero DELETE, zero restore', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Milk', brand: 'Horizon' }, { name: 'Eggs' }])
    const before = await itemIds(page)
    const milkId = before.find(i => i.name === 'Milk')!.id

    await swipeLeft(page, 'Horizon Milk')
    await expect(page.getByRole('button', { name: 'Edit Horizon Milk', exact: true })).toHaveCount(0)
    await expect(penny(page).getByText('Removed Horizon Milk.', { exact: true }).first()).toBeVisible()
    const undo = penny(page).getByRole('button', { name: 'Undo', exact: true })
    await expect(undo).toBeVisible()
    await undo.click()

    await expect(page.getByRole('button', { name: 'Edit Horizon Milk', exact: true })).toBeVisible()
    await expect(undo).toHaveCount(0)
    // Well past the window: still nothing sent, and the server kept the same row.
    await page.waitForTimeout(UNDO_WINDOW_MS + 1500)
    expect(reqs.deletes).toEqual([])
    expect(reqs.restores).toEqual([])
    const after = await itemIds(page)
    expect(after.find(i => i.name === 'Milk')?.id).toBe(milkId)
    await expect(page.getByRole('button', { name: 'Edit Horizon Milk', exact: true })).toBeVisible()
  })

  test('the window lapses: exactly one DELETE and the Undo button leaves the bar', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Bread' }, { name: 'Eggs' }])
    await swipeLeft(page, 'Bread')
    const undo = penny(page).getByRole('button', { name: 'Undo', exact: true })
    await expect(undo).toBeVisible()
    await page.waitForTimeout(UNDO_WINDOW_MS - 2000)
    expect(reqs.deletes).toEqual([])
    // The window ends at 5 s: well inside the next 4 s, never at the old 10 s.
    await expect(undo).toHaveCount(0, { timeout: 4000 })
    await page.waitForTimeout(1000)
    expect(reqs.deletes).toHaveLength(1)
    expect((await itemIds(page)).map(i => i.name)).toEqual(['Eggs'])
    await page.reload()
    await expect(page.getByText('Eggs', { exact: true })).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText('Bread', { exact: true })).toHaveCount(0)
    expect(reqs.restores).toEqual([])
  })

  test('a second swipe commits the first at once; Undo restores the second only', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Apples' }, { name: 'Butter' }, { name: 'Cheese' }])
    const ids = await itemIds(page)
    await swipeLeft(page, 'Apples')
    await swipeLeft(page, 'Butter')
    await expect.poll(() => reqs.deletes).toEqual([`/api/list/${ids.find(i => i.name === 'Apples')!.id}`])
    await expect(penny(page).getByText('Removed Butter.', { exact: true }).first()).toBeVisible()
    await penny(page).getByRole('button', { name: 'Undo', exact: true }).click()
    await expect(page.getByRole('button', { name: 'Edit Butter', exact: true })).toBeVisible()
    await expect(page.getByRole('button', { name: 'Edit Apples', exact: true })).toHaveCount(0)
    await page.waitForTimeout(UNDO_WINDOW_MS + 1000)
    expect(reqs.deletes).toHaveLength(1)
    expect((await itemIds(page)).map(i => i.name).sort()).toEqual(['Butter', 'Cheese'])
  })

  test('another Penny message replacing the undo message commits at once', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Rice' }, { name: 'Beans' }])
    await swipeLeft(page, 'Rice')
    await expect(penny(page).getByRole('button', { name: 'Undo', exact: true })).toBeVisible()
    // Sending Penny a message puts her status in the bar, which replaces the undo message.
    await page.getByRole('textbox', { name: 'Add items or tell Penny anything' }).fill('clear my list')
    await page.getByRole('textbox', { name: 'Add items or tell Penny anything' }).press('Enter')
    await expect.poll(() => reqs.deletes.length, { timeout: 8000 }).toBe(1)
    await expect(penny(page).getByRole('button', { name: 'Undo', exact: true })).toHaveCount(0)
  })

  test('leaving the home screen commits at once', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Pasta' }, { name: 'Sauce' }])
    await swipeLeft(page, 'Pasta')
    await expect(penny(page).getByRole('button', { name: 'Undo', exact: true })).toBeVisible()
    await navigateTo(page, 'Profile')
    await expect.poll(() => reqs.deletes.length, { timeout: 4000 }).toBe(1)
    await expect.poll(async () => (await itemIds(page)).map(i => i.name)).toEqual(['Sauce'])
  })

  test('the page being hidden commits at once', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Tea' }, { name: 'Sugar' }])
    await swipeLeft(page, 'Tea')
    await expect(penny(page).getByRole('button', { name: 'Undo', exact: true })).toBeVisible()
    await page.evaluate(() => {
      Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await expect.poll(() => reqs.deletes.length, { timeout: 4000 }).toBe(1)
  })

  test('a housemate change (SSE list-update) during the window does not bring the row back', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Lettuce' }, { name: 'Tomatoes' }])
    await swipeLeft(page, 'Lettuce')
    await expect(penny(page).getByRole('button', { name: 'Undo', exact: true })).toBeVisible()
    // A change from elsewhere: the server pushes list-update and the app reloads the list.
    await addItemViaAPI(page, { name: 'Onions' })
    await expect(page.getByText('Onions', { exact: true })).toBeVisible({ timeout: 8000 })
    await expect(page.getByRole('button', { name: 'Edit Lettuce', exact: true })).toHaveCount(0)
    expect(reqs.deletes).toEqual([])
  })

  test('a DELETE that fails brings the row back with the error toast; a 404 does not', async ({ page }) => {
    await setup(page, [{ name: 'Flour' }, { name: 'Salt' }])
    let intercepted = 0
    await page.route(/\/api\/list\/\d+(\?.*)?$/, route => {
      if (route.request().method() !== 'DELETE') return route.fallback()
      intercepted++
      return route.fulfill({ status: 500, body: '{}' })
    })
    await swipeLeft(page, 'Flour')
    await expect(page.getByRole('button', { name: 'Edit Flour', exact: true })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Edit Flour', exact: true })).toBeVisible({ timeout: UNDO_WINDOW_MS + 4000 })
    expect(intercepted).toBe(1)
    await expect(penny(page).getByText("Couldn't delete that item — please try again", { exact: true }).first()).toBeVisible()

    await page.unroute(/\/api\/list\/\d+(\?.*)?$/)
    await page.route(/\/api\/list\/\d+(\?.*)?$/, route =>
      route.request().method() === 'DELETE' ? route.fulfill({ status: 404, body: '{}' }) : route.fallback())
    await swipeLeft(page, 'Salt')
    await expect(penny(page).getByText('Removed Salt.', { exact: true }).first()).toBeVisible()
    await page.waitForTimeout(UNDO_WINDOW_MS + 1000)
    await expect(page.getByRole('button', { name: 'Edit Salt', exact: true })).toHaveCount(0)
    await expect(penny(page).getByText("Couldn't delete that item — please try again")).toHaveCount(0)
  })

  test('Undo is at least 44 x 44 px at a 20px root font, focusable, and works with Enter', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Oats' }, { name: 'Honey' }])
    await page.evaluate(() => { document.documentElement.style.fontSize = '20px' })
    await swipeLeft(page, 'Oats')
    const undo = penny(page).getByRole('button', { name: 'Undo', exact: true })
    await expect(undo).toBeVisible()
    const box = await undo.boundingBox()
    expect(box!.width).toBeGreaterThanOrEqual(44)
    expect(box!.height).toBeGreaterThanOrEqual(44)
    // The message is announced through Penny's existing polite live region.
    await expect(penny(page).locator('[aria-live="polite"]')).toHaveText('Removed Oats.')
    await undo.focus()
    await expect(undo).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page.getByRole('button', { name: 'Edit Oats', exact: true })).toBeVisible()
    expect(reqs.deletes).toEqual([])
  })

  test('Space on Undo also restores', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Jam' }, { name: 'Toast' }])
    await swipeLeft(page, 'Jam')
    const undo = penny(page).getByRole('button', { name: 'Undo', exact: true })
    await undo.focus()
    await page.keyboard.press('Space')
    await expect(page.getByRole('button', { name: 'Edit Jam', exact: true })).toBeVisible()
    expect(reqs.deletes).toEqual([])
  })

  test('in the done state (every item checked) a swipe still gets Undo and nothing is sent', async ({ page }) => {
    const reqs = watchRequests(page)
    await setup(page, [{ name: 'Coffee' }, { name: 'Filters' }])
    await page.getByRole('button', { name: 'Check off Coffee', exact: true }).click()
    await page.getByRole('button', { name: 'Check off Filters', exact: true }).click()
    // Penny's done message, with its buttons, is in the bar.
    await expect(penny(page).getByRole('button', { name: /^Clear (all \d+ items|checked items)$/ })).toBeVisible({ timeout: 15_000 })
    // A finished department folds up (600 ms after the last check); wait for that, then open it.
    await expect(page.getByRole('button', { name: 'Edit Coffee', exact: true })).toHaveCount(0)
    await page.getByRole('button', { name: /^Other, 2 of 2 items checked$/ }).click()
    await swipeLeft(page, 'Coffee')
    await expect(penny(page).getByText('Removed Coffee.', { exact: true }).first()).toBeVisible()
    const undo = penny(page).getByRole('button', { name: 'Undo', exact: true })
    await expect(undo).toBeVisible()
    await page.waitForTimeout(1500)
    expect(reqs.deletes).toEqual([])
    await undo.click()
    await expect(page.getByRole('button', { name: 'Edit Coffee', exact: true })).toBeVisible()
    await page.waitForTimeout(UNDO_WINDOW_MS)
    expect(reqs.deletes).toEqual([])
    expect((await itemIds(page)).map(i => i.name).sort()).toEqual(['Coffee', 'Filters'])
  })
})
