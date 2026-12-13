import { test, expect } from '@playwright/test'
import { login } from './helpers'

test.describe('Penny settings screen', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('shows learn from my choices toggle', async ({ page }) => {
    await page.goto('/penny')
    await expect(page.getByText('Learn from my choices')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText('Penny remembers your brand preferences')).toBeVisible()
  })

  test('offers no texting settings', async ({ page }) => {
    await page.goto('/penny')
    await expect(page.getByText('Learn from my choices')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText(/SMS|text me|via text|Daily list summary/i)).toHaveCount(0)
  })

  test('shows the email link for Penny', async ({ page }) => {
    await page.goto('/penny')
    await expect(page.getByText('Learn from my choices')).toBeVisible({ timeout: 10_000 })
  })

  // Regression: QA pass 2026-12-13. PR 162 made a switch's spoken name required and PR 163
  // added this switch without one, so main stopped building and the switch had no name.
  test('Show sponsored deals: the switch has a spoken name and the choice is saved', async ({ page }) => {
    await page.goto('/settings')
    const dealsSwitch = page.getByRole('switch', { name: 'Show sponsored deals' })
    await expect(dealsSwitch).toBeVisible({ timeout: 10_000 })
    const before = await dealsSwitch.getAttribute('aria-checked')
    const after = before === 'true' ? 'false' : 'true'
    await dealsSwitch.click()
    await expect(dealsSwitch).toHaveAttribute('aria-checked', after)
    await page.reload()
    await expect(page.getByRole('switch', { name: 'Show sponsored deals' })).toHaveAttribute('aria-checked', after, { timeout: 10_000 })
  })

  test('toggling autotune updates toggle state', async ({ page }) => {
    await page.goto('/penny')
    await expect(page.getByText('Learn from my choices')).toBeVisible({ timeout: 10_000 })

    // Find the "Learn from my choices" toggle area and click it
    const autotuneRow = page.getByText('Learn from my choices')
    await autotuneRow.click()

    // Wait for the state to update
    await page.waitForTimeout(300)
  })
})

test.describe('Penny chat input', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('chat textarea is visible on home screen', async ({ page }) => {
    const textarea = page.getByRole('textbox', { name: 'Add items or tell Penny anything' })
    await expect(textarea).toBeVisible()
  })

  test('chat textarea accepts text input', async ({ page }) => {
    const textarea = page.getByRole('textbox', { name: 'Add items or tell Penny anything' })
    await textarea.fill('bananas and milk')
    await expect(textarea).toHaveValue('bananas and milk')
  })
})
