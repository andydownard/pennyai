import { test, expect, type Page } from '@playwright/test'
import { login, getSessionCookie, homeInput } from './helpers'

/**
 * G30 (panel B item 2): Penny asks about allergies and diets on the second
 * item, never the first. "Yes" opens the "Allergies and diets" sheet; the same
 * sheet sits behind a row in Penny settings. Asked once per user, on every
 * device (the ob_diet flag is stored on the server).
 */

// page.route() does not see a request the app's service worker has intercepted.
test.use({ serviceWorkers: 'block' })

const ASK = 'Does anyone in your household have a food allergy or special diet?'
const penny = (page: Page) => page.getByRole('region', { name: 'Penny' })
const sheet = (page: Page) => page.getByTestId('dietary-sheet')

/**
 * Penny's parse is stubbed (no model in tests): the stub adds the item for
 * real through POST /api/list, so it survives a reload, and answers as a
 * parse would.
 */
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

async function addByChat(page: Page, name: string) {
  await homeInput(page).fill(name)
  await homeInput(page).press('Enter')
  await expect(page.getByText(name, { exact: true }).first()).toBeVisible({ timeout: 10_000 })
}

/** Waits past the 3-second delay and the typing, and checks the question never came. */
async function expectNoQuestion(page: Page) {
  await page.waitForTimeout(5_500)
  await expect(penny(page).getByText(ASK)).toHaveCount(0)
}

async function preferences(page: Page) {
  const res = await page.request.get('/api/preferences', { headers: { Cookie: `session=${await getSessionCookie(page)}` } })
  expect(res.ok()).toBe(true)
  return res.json() as Promise<{ allergens: string[]; diets: string[] }>
}

test.describe('Penny asks about allergies and diets', () => {
  test.beforeEach(async ({ page }) => {
    await login(page, 'Sam Lee')
    await stubParse(page)
  })

  test('T1: not at the first item; at the second; "No" ends it on every device', async ({ page, browser }) => {
    test.slow()
    await addByChat(page, 'Bananas')
    await expectNoQuestion(page)

    await addByChat(page, 'Milk')
    await expect(penny(page).getByText(ASK).first()).toBeVisible({ timeout: 10_000 })
    await expect(penny(page).getByRole('button', { name: 'Yes', exact: true })).toBeVisible()
    await penny(page).getByRole('button', { name: 'No', exact: true }).click()
    await expect(penny(page).getByText('Got it. You can add them later in Penny settings.').first()).toBeVisible({ timeout: 10_000 })

    // Reload: the question never comes back.
    await page.reload({ waitUntil: 'domcontentloaded' })
    await expect(homeInput(page)).toBeVisible({ timeout: 10_000 })
    await addByChat(page, 'Bread')
    await expectNoQuestion(page)

    // A second device (empty localStorage, same session): the server flag holds.
    const other = await browser.newContext({ serviceWorkers: 'block' })
    await other.addCookies([{ name: 'session', value: await getSessionCookie(page), url: 'http://localhost:8080' }])
    const page2 = await other.newPage()
    await stubParse(page2)
    await page2.goto('/', { waitUntil: 'domcontentloaded' })
    await expect(homeInput(page2)).toBeVisible({ timeout: 10_000 })
    await expect.poll(() => page2.evaluate(() => localStorage.getItem('ob_diet')), { timeout: 10_000 }).toBe('1')
    await addByChat(page2, 'Eggs')
    await expectNoQuestion(page2)
    await other.close()
  })

  test('T2: "Yes", Peanuts and Vegan, Save; the settings row shows both', async ({ page }) => {
    await addByChat(page, 'Bananas')
    await addByChat(page, 'Milk')
    await penny(page).getByRole('button', { name: 'Yes', exact: true }).click({ timeout: 10_000 })
    await expect(sheet(page)).toBeVisible()
    const save = sheet(page).getByRole('button', { name: 'Save' })
    await expect(save).toBeDisabled()
    await sheet(page).getByRole('button', { name: 'Peanuts' }).click()
    await sheet(page).getByRole('button', { name: 'Vegan' }).click()
    await expect(sheet(page).getByRole('button', { name: 'Peanuts' })).toHaveAttribute('aria-pressed', 'true')
    await save.click()
    await expect(sheet(page)).toBeHidden()
    await expect(penny(page).getByText("Got it. I'll remember that.").first()).toBeVisible({ timeout: 10_000 })

    const prefs = await preferences(page)
    expect(prefs.allergens).toEqual(['peanut'])
    expect(prefs.diets).toEqual(['vegan'])

    await page.goto('/penny', { waitUntil: 'domcontentloaded' })
    await page.getByRole('button', { name: /Allergies and diets/ }).click({ timeout: 10_000 })
    await expect(sheet(page).getByRole('button', { name: 'Peanuts' })).toHaveAttribute('aria-pressed', 'true')
    await expect(sheet(page).getByRole('button', { name: 'Vegan' })).toHaveAttribute('aria-pressed', 'true')
    await expect(sheet(page).getByRole('button', { name: 'Milk' })).toHaveAttribute('aria-pressed', 'false')
  })
})

test.describe('Allergies and diets sheet at 375 px and a 20 px root font', () => {
  test.use({ viewport: { width: 375, height: 812 } })

  test('T3: every chip and button is at least 44 by 44 px, and nothing clips', async ({ page }) => {
    await login(page, 'Sam Lee')
    await page.goto('/penny', { waitUntil: 'domcontentloaded' })
    await page.evaluate(() => { document.documentElement.style.fontSize = '20px' })
    await page.getByRole('button', { name: /Allergies and diets/ }).click({ timeout: 10_000 })
    await expect(sheet(page)).toBeVisible()
    await page.getByRole('button', { name: 'Peanuts' }).click()

    const controls = sheet(page).locator('button, input')
    const n = await controls.count()
    expect(n).toBe(13 + 1 + 2) // 13 chips, the field, Save and Cancel
    const box = (await sheet(page).boundingBox())!
    for (let i = 0; i < n; i++) {
      const c = controls.nth(i)
      const b = (await c.boundingBox())!
      const label = (await c.textContent()) || (await c.getAttribute('id'))
      expect(b.height, `${label} height`).toBeGreaterThanOrEqual(44)
      expect(b.width, `${label} width`).toBeGreaterThanOrEqual(44)
      expect(b.x, `${label} left edge`).toBeGreaterThanOrEqual(box.x - 0.5)
      expect(b.x + b.width, `${label} right edge`).toBeLessThanOrEqual(box.x + box.width + 0.5)
    }
    // The chips wrap: no horizontal overflow anywhere in the sheet.
    const overflow = await sheet(page).evaluate(el => el.scrollWidth - el.clientWidth)
    expect(overflow).toBeLessThanOrEqual(0)
  })
})
