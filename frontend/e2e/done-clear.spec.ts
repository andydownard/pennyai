import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

/**
 * The clear button in Penny's "you're done" message.
 *
 * Penny types that message once, when the last item is checked, and its buttons stay in her
 * bar. If a household member adds an item afterwards, the button must still clear only what is
 * checked: it must never delete the new, unchecked item too.
 */

// Before the fix the label is "Clear all N items" (N as of the moment the message was typed).
const ANY_CLEAR_BUTTON = /^Clear (all \d+ items|checked items)$/

const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })

async function listNames(page: Page): Promise<string[]> {
  const res = await page.request.get('/api/list', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  expect(res.ok()).toBe(true)
  return ((await res.json()) as Array<{ name: string }>).map(i => i.name)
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
})
