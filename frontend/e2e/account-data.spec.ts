import { test, expect } from '@playwright/test'
import { addItemViaAPI, login, loginScreen } from './helpers'

// Build requirement 6: Download my data and Delete my account in Settings,
// end to end against the real server and its background job.
test.describe('Your data', () => {
  test.beforeEach(async ({ page }) => {
    await login(page, 'Alex Morgan')
  })

  test('Download my data gives a file of my list; Delete my account signs me out and ends the link', async ({ page }) => {
    await addItemViaAPI(page, { name: 'Oat milk', department: 'Dairy & Eggs' })

    await page.goto('/settings', { waitUntil: 'domcontentloaded' })
    await page.getByRole('button', { name: 'Download my data' }).click({ timeout: 10_000 })
    // The background job builds waiting files every few seconds.
    const link = page.getByRole('link', { name: 'Download ready' })
    await expect(link).toBeVisible({ timeout: 20_000 })
    const href = await link.getAttribute('href')
    expect(href).toMatch(/^\/api\/account\/export\/download\?token=[0-9a-f]{64}$/)
    const file = await page.request.get(href!)
    expect(file.status()).toBe(200)
    const data = await file.json()
    expect(data.profile.name).toBe('Alex Morgan')
    expect(data.list_items.map((i: { name: string }) => i.name)).toContain('Oat milk')

    await page.getByRole('button', { name: 'Delete my account' }).click()
    const alert = page.getByRole('alertdialog', { name: 'Delete your account?' })
    await expect(alert).toContainText('Your list and history are deleted within 30 days.')
    await alert.getByRole('button', { name: 'Delete' }).click()
    await expect(loginScreen(page)).toBeVisible({ timeout: 10_000 })

    expect((await page.request.get('/api/settings')).status()).toBe(401)
    expect((await page.request.get(href!)).status()).toBe(404)
  })

  test('Cancel keeps the account', async ({ page }) => {
    await page.goto('/settings', { waitUntil: 'domcontentloaded' })
    await page.getByRole('button', { name: 'Delete my account' }).click({ timeout: 10_000 })
    const alert = page.getByRole('alertdialog', { name: 'Delete your account?' })
    await alert.getByRole('button', { name: 'Cancel' }).click()
    await expect(alert).toBeHidden()
    expect((await page.request.get('/api/settings')).status()).toBe(200)
  })
})
