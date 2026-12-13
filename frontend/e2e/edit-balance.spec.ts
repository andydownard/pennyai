import { test, expect } from '@playwright/test'
import { login, addItemViaAPI } from './helpers'

test.describe('Edit item short form', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
    await addItemViaAPI(page, { name: 'Whole milk', department: 'Dairy & Eggs' })
    await page.reload()
    await page.getByText('Whole milk', { exact: true }).click()
  })

  test('shows the short form and hides Notes until More details', async ({ page }) => {
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await expect(sheet).toBeVisible()
    await expect(sheet.getByRole('combobox', { name: 'Department' })).toBeVisible()
    await expect(sheet.getByRole('combobox', { name: 'Priority' })).toHaveValue('normal')
    await expect(sheet.getByLabel('Notes')).toHaveCount(0)
    await sheet.getByRole('button', { name: /more details/i }).click()
    await expect(sheet.getByLabel('Notes')).toBeVisible()
    // A just-added item has one history entry, so History shows.
    await expect(sheet.getByText('History')).toBeVisible()
  })

  test('priority select makes the item urgent', async ({ page }) => {
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await sheet.getByRole('combobox', { name: 'Priority' }).selectOption('urgent')
    await expect(sheet.getByRole('combobox', { name: 'Priority' })).toHaveValue('urgent')
    await sheet.getByRole('button', { name: 'Close edit item' }).click()
    await expect(page.getByText('Urgent').first()).toBeVisible()
  })

  test('editing the name and saving keeps the item', async ({ page }) => {
    const sheet = page.getByRole('dialog', { name: 'Edit item' })
    await sheet.getByLabel('Name').fill('Oat milk')
    await sheet.getByRole('button', { name: 'Save' }).click()
    await expect(page.getByText('Oat milk', { exact: true })).toBeVisible()
  })
})

test.describe('Balance (Earnings) screen', () => {
  test('empty state has no 30% promise, no payout schedule and no Pending', async ({ page }) => {
    await login(page)
    await page.goto('/earnings', { waitUntil: 'domcontentloaded' })
    await expect(page.getByText('Try a deal and get paid.')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByRole('button', { name: 'Go to my list' })).toBeVisible()
    await expect(page.getByText('30%')).toHaveCount(0)
    await expect(page.getByText('Paid monthly', { exact: false })).toHaveCount(0)
    await expect(page.getByText('Pending', { exact: true })).toHaveCount(0)
  })

  test('shows Available, Coming, Sending and Paid, and "Cash out opens soon." while cash out is closed', async ({ page }) => {
    await login(page)
    const row = (id: number, state: string, status: string, cents: number, extra: Record<string, unknown> = {}) => ({
      id, offer_brand: 'Acme', offer_product: `Milk ${id}`, competitor_product: 'milk', original_item_name: 'milk',
      amount_cents: cents, status, state, created_at: '2026-12-03T10:00:00Z', attachment_path: '',
      available_on: '', receipt_due: '', paid_at: '', sent_to: '', payout_id: 0, ...extra,
    })
    await page.route(url => url.pathname === '/api/earnings', route => route.fulfill({
      json: {
        transactions: [
          row(1, 'available', 'verified', 400),
          row(2, 'needs_receipt', 'pending', 80),
          row(3, 'sending', 'issued', 150, { sent_to: 'alexm', payout_id: 7 }),
          row(4, 'paid', 'paid', 425, { sent_to: 'alexm', paid_at: '2026-11-20T10:00:00Z', payout_id: 6 }),
        ],
        total_cents: 1055, pending_cents: 80, paid_cents: 425, display_amount: '$10.55',
        available_cents: 400, coming_cents: 80, needs_receipt_cents: 80, sending_cents: 150,
        venmo_username: 'alexm', last_payout: { payout_id: 7, status: 'sending', amount_cents: 150, venmo_username: 'alexm' },
        celebrate: null, failed_payouts: [], cashout_enabled: false,
      },
    }))
    await page.goto('/earnings', { waitUntil: 'domcontentloaded' })
    await expect(page.getByText('Available balance')).toBeVisible({ timeout: 10_000 })
    await expect(page.locator('[data-total]')).toHaveText('$4.00')
    await expect(page.getByText('Cash out opens soon.')).toBeVisible()
    await expect(page.getByRole('button', { name: /^(Send|Cash out) \$/ })).toHaveCount(0)
    await expect(page.getByText('Up to $0.80 coming.')).toBeVisible()
    await expect(page.getByText('Sending $1.50 to @alexm.')).toBeVisible()
    await expect(page.getByText('Paid so far $4.25')).toBeVisible()
    await expect(page.getByText('Sending', { exact: true })).toBeVisible() // the row badge, not Paid
    await expect(page.getByText('30%')).toHaveCount(0)
    await expect(page.getByText('Pending', { exact: true })).toHaveCount(0)
  })
})
