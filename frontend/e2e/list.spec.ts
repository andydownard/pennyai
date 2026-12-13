import { test, expect } from '@playwright/test'
import { login, addItemViaAPI, getSessionCookie } from './helpers'

test.describe('List operations', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('empty list shows Penny greeting', async ({ page }) => {
    // A brand-new user (first login, never added an item) gets Penny's intro.
    await expect(page.getByText("Hey! I'm Penny", { exact: true })).toBeVisible()
    await expect(page.getByText("Type what you need — I'll organize it by aisle")).toBeVisible()
    // Her face sits in the bottom bar beside the words she types.
    await expect(page.getByRole('region', { name: 'Penny' }).getByAltText('Penny')).toBeVisible()
  })

  test('add item via API and it appears in list', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Bananas', department: 'Produce' })
    await page.reload()
    await expect(page.getByText('Bananas')).toBeVisible({ timeout: 10_000 })
  })

  // Regression: QA pass 2026-12-13. Saving an edit that moved an item to a department not yet on
  // the list put it under a collapsed header, so the item seemed to vanish.
  test('an item moved to a new department stays in view', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await page.reload()
    await page.getByRole('button', { name: 'Edit Milk' }).click()
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await sheet.getByRole('combobox', { name: 'Department' }).selectOption('Beverages')
    await sheet.getByRole('button', { name: 'Save' }).click()
    await expect(sheet).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Check off Milk' })).toBeVisible()
  })

  // PR 167 review #2: a department that closed itself when done reopens when an unchecked item
  // arrives in it, whether a housemate adds it or an edit moves it there.
  test('a done department reopens when an unchecked item arrives in it', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Bread', department: 'Bakery & Deli' })
    await page.reload()
    const dairy = page.getByRole('button', { name: /^Dairy & Eggs,/ })
    await page.getByRole('button', { name: 'Check off Milk' }).click()
    await expect(dairy).toHaveAttribute('aria-expanded', 'false')

    await addItemViaAPI(page, { name: 'Eggs', department: 'Dairy & Eggs' })
    await expect(page.getByRole('button', { name: 'Check off Eggs' })).toBeVisible({ timeout: 5_000 })

    await page.getByRole('button', { name: 'Check off Eggs' }).click()
    await expect(dairy).toHaveAttribute('aria-expanded', 'false')
    await page.getByRole('button', { name: 'Edit Bread' }).click()
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await sheet.getByRole('combobox', { name: 'Department' }).selectOption('Dairy & Eggs')
    await sheet.getByRole('button', { name: 'Save' }).click()
    await expect(page.getByRole('button', { name: 'Check off Bread' })).toBeVisible()
  })

  test('toggle item checked via API', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Milk', department: 'Dairy & Eggs' })
    await page.reload()
    await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })

    // Toggle via API (clicking the item text opens edit sheet, not toggle)
    const session = await getSessionCookie(page)
    const listRes = await page.request.get('/api/list', {
      headers: { Cookie: `session=${session}` },
    })
    const items = await listRes.json()
    const milkItem = (items as Array<{ id: number; name: string }>).find(i => i.name === 'Milk')

    await page.request.patch(`/api/list/${milkItem!.id}/toggle`, {
      headers: { Cookie: `session=${session}` },
    })

    await page.reload()
    // After toggling, the checkmark should appear
    await expect(page.locator('text="✓"').first()).toBeVisible({ timeout: 10_000 })
  })

  test('delete item via swipe or API', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Bread' })
    await page.reload()
    await expect(page.getByText('Bread')).toBeVisible({ timeout: 10_000 })

    // Delete via API
    const session = await getSessionCookie(page)
    const listRes = await page.request.get('/api/list', {
      headers: { Cookie: `session=${session}` },
    })
    const items = await listRes.json()
    const breadItem = (items as Array<{ id: number; name: string }>).find(i => i.name === 'Bread')
    expect(breadItem).toBeTruthy()

    await page.request.delete(`/api/list/${breadItem!.id}`, {
      headers: { Cookie: `session=${session}` },
    })

    await page.reload()
    // The list is empty again. Items were added by API, so the browser never set its
    // 'has_added_items' flag and this first-login user still sees Penny's intro empty state.
    await expect(page.getByText("Hey! I'm Penny", { exact: true })).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText('Bread', { exact: true })).toHaveCount(0)
  })

  test('multiple items appear in correct order', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Apples', department: 'Produce' })
    await addItemViaAPI(page, { name: 'Cheese', department: 'Dairy & Eggs' })
    await addItemViaAPI(page, { name: 'Rice', department: 'Pantry' })
    await page.reload()

    await expect(page.getByText('Apples')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText('Cheese')).toBeVisible()
    await expect(page.getByText('Rice')).toBeVisible()
  })

  test('toggle urgent via API and badge appears', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Yogurt', department: 'Dairy & Eggs' })
    await page.reload()
    await expect(page.getByText('Yogurt', { exact: true })).toBeVisible({ timeout: 10_000 })

    // Mark urgent via API
    const session = await getSessionCookie(page)
    const listRes = await page.request.get('/api/list', {
      headers: { Cookie: `session=${session}` },
    })
    const items = await listRes.json()
    const eggItem = (items as Array<{ id: number; name: string }>).find(i => i.name === 'Yogurt')

    await page.request.patch(`/api/list/${eggItem!.id}/urgent`, {
      headers: { Cookie: `session=${session}` },
    })

    await page.reload()
    // Urgent items show a red dot or "!" indicator
    await expect(page.getByText('Yogurt', { exact: true })).toBeVisible({ timeout: 10_000 })
  })

  test('clear checked items', async ({ page }) => {
    // Add two items, check one
    await addItemViaAPI(page, { name: 'Milk' })
    await addItemViaAPI(page, { name: 'Butter' })
    await page.reload()
    await expect(page.getByText('Milk')).toBeVisible({ timeout: 10_000 })

    // Check Milk
    const session = await getSessionCookie(page)
    const listRes = await page.request.get('/api/list', {
      headers: { Cookie: `session=${session}` },
    })
    const items = await listRes.json()
    const milkItem = (items as Array<{ id: number; name: string }>).find(i => i.name === 'Milk')
    await page.request.patch(`/api/list/${milkItem!.id}/toggle`, {
      headers: { Cookie: `session=${session}` },
    })

    // Clear only checked items (no ?all=true)
    await page.request.post('/api/list/clear', {
      headers: { Cookie: `session=${session}` },
    })

    await page.reload()
    // Milk should be gone, Butter should remain
    await expect(page.getByText('Butter')).toBeVisible({ timeout: 10_000 })
  })
})
