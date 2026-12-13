import { test, expect, type Page } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

// The item sheet shows the list's copy of the item. When a claim or urgent change
// fails, the list rolls the item back and the sheet rolls back with it; a failed
// change must not look saved in the sheet ("Did you get milk?").

async function openSheet(page: Page, name: string) {
  await addItemViaAPI(page, { name, department: 'Dairy & Eggs' })
  await page.reload()
  await page.getByText(name, { exact: true }).click()
  const sheet = page.getByRole('dialog', { name: 'Edit item' })
  await expect(sheet).toBeVisible()
  return sheet
}

test.describe('item sheet follows the list', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('a claim the server takes shows as claimed', async ({ page }) => {
    const sheet = await openSheet(page, 'Whole milk')
    await expect(sheet.getByText("I'll get it")).toBeVisible()
    await sheet.getByRole('switch').click()
    await expect(sheet.getByText("You're getting this")).toBeVisible()
  })

  test('a claim the server refuses rolls back in the sheet', async ({ page }) => {
    await page.route(/\/api\/list\/\d+\/claim$/, route => route.fulfill({ status: 500, body: '{}' }))
    const sheet = await openSheet(page, 'Whole milk')
    await sheet.getByRole('switch').click()
    await expect(page.getByText("Couldn't claim that item — please try again").first()).toBeVisible()
    await expect(sheet.getByText("I'll get it")).toBeVisible()
    await expect(sheet.getByRole('switch')).toHaveAttribute('aria-checked', 'false')
  })

  test('an urgent change the server refuses rolls back in the sheet', async ({ page }) => {
    await page.route(/\/api\/list\/\d+\/urgent$/, route => route.fulfill({ status: 500, body: '{}' }))
    const sheet = await openSheet(page, 'Whole milk')
    await sheet.getByRole('combobox', { name: 'Priority' }).selectOption('urgent')
    await expect(page.getByText("Couldn't update that item — please try again").first()).toBeVisible()
    await expect(sheet.getByRole('combobox', { name: 'Priority' })).toHaveValue('normal')
  })

  test('the sheet closes when a housemate deletes its item', async ({ page }) => {
    const sheet = await openSheet(page, 'Whole milk')
    await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
    await expect(page.getByText('Eggs', { exact: true })).toBeVisible({ timeout: 15_000 })
    await expect(sheet).toBeVisible()
    // A housemate deletes the milk; the server pushes list-update and the app reloads the list.
    const cookie = `session=${await getSessionCookie(page)}`
    const list = (await (await page.request.get('/api/list', { headers: { Cookie: cookie } })).json()) as Array<{ id: number; name: string }>
    const milk = list.find(i => i.name === 'Whole milk')!
    expect((await page.request.delete(`/api/list/${milk.id}`, { headers: { Cookie: cookie } })).ok()).toBe(true)
    await expect(sheet).toHaveCount(0, { timeout: 15_000 })
    await expect(page.getByText('Whole milk', { exact: true })).toHaveCount(0)
    await expect(page.getByText('Eggs', { exact: true })).toBeVisible()
  })
})
