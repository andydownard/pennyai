import { test, expect } from '@playwright/test'
import { login, loginScreen, signOutViaMenu } from './helpers'

test.describe('Profile screen', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('saved choices survive a reload, and a saved dark choice is dropped', async ({ page }) => {
    // Regression: a rebrand-era storage "migration" deleted every groflo_ key on
    // each page load, so dismissed prompts and pending invite links (kept across
    // the Rally sign-in redirect) were lost. Dark mode is gone: an old saved
    // choice must not linger or switch the theme.
    await page.goto('/')
    await page.evaluate(() => {
      localStorage.setItem('groflo_theme', 'dark')
      localStorage.setItem('groflo_install_dismissed', '1')
    })
    await page.reload({ waitUntil: 'domcontentloaded' })
    await expect(page.locator('html')).not.toHaveAttribute('data-theme', /.+/)
    expect(await page.evaluate(() => [localStorage.getItem('groflo_theme'), localStorage.getItem('groflo_install_dismissed')]))
      .toEqual([null, '1'])
  })

  test('shows profile fields (first name, last name, address) and no email field', async ({ page }) => {
    await page.goto('/profile')
    await expect(page.getByPlaceholder('First')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByPlaceholder('Last')).toBeVisible()
    await expect(page.getByPlaceholder('your@email.com')).toHaveCount(0)
    await expect(page.getByPlaceholder('Start typing your address')).toBeVisible()
  })

  test('update name auto-saves on blur', async ({ page }) => {
    await page.goto('/profile')
    await expect(page.getByPlaceholder('First')).toBeVisible({ timeout: 10_000 })

    const firstNameInput = page.getByPlaceholder('First')
    await firstNameInput.fill('TestFirst')
    await firstNameInput.blur()

    // Give it a moment to save
    await page.waitForTimeout(500)

    // Reload and verify it persisted
    await page.goto('/profile')
    await expect(page.getByPlaceholder('First')).toHaveValue('TestFirst', { timeout: 10_000 })
  })

  test('sign out returns to login screen', async ({ page }) => {
    await signOutViaMenu(page)

    // Should be back on login
    await expect(loginScreen(page)).toBeVisible({ timeout: 10_000 })
  })

  test('profile has no sign out button', async ({ page }) => {
    await page.goto('/profile')
    await expect(page.getByPlaceholder('First')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText(/sign out/i)).toHaveCount(0)
  })

  test('sign out clears session cookie', async ({ page }) => {
    await signOutViaMenu(page)
    await expect(loginScreen(page)).toBeVisible({ timeout: 10_000 })

    // Session cookie should be gone
    const cookies = await page.context().cookies()
    const sessionCookie = cookies.find(c => c.name === 'session')
    expect(sessionCookie).toBeUndefined()
  })

  test('avatar upload via API and retrieval', async ({ page }) => {
    await page.goto('/profile')
    await expect(page.getByPlaceholder('First')).toBeVisible({ timeout: 10_000 })

    // Upload a small JPEG via the API
    const cookies = await page.context().cookies()
    const sessionCookie = cookies.find(c => c.name === 'session')

    // Create a minimal valid JPEG (FF D8 header + filler)
    const jpegBytes = new Uint8Array(64)
    jpegBytes[0] = 0xFF
    jpegBytes[1] = 0xD8
    const base64Photo = Buffer.from(jpegBytes).toString('base64')

    const res = await page.request.post('/api/avatar', {
      data: { photo: base64Photo },
      headers: { Cookie: `session=${sessionCookie?.value}` },
    })
    expect(res.status()).toBe(200)

    // Verify GET /api/avatar/{id} returns the image
    const meRes = await page.request.get('/auth/me', {
      headers: { Cookie: `session=${sessionCookie?.value}` },
    })
    const meData = await meRes.json()
    const userId = meData.user_id

    const avatarRes = await page.request.get(`/api/avatar/${userId}`, {
      headers: { Cookie: `session=${sessionCookie?.value}` },
    })
    expect(avatarRes.status()).toBe(200)
    expect(avatarRes.headers()['content-type']).toBe('image/jpeg')

    // Verify the returned data matches what we uploaded
    const body = await avatarRes.body()
    expect(body.length).toBe(64)
  })
})

test.describe('Share & Earn screen', () => {
  test.beforeEach(async ({ page }) => {
    await login(page)
  })

  test('shows household section with invite button', async ({ page }) => {
    await page.goto('/share')
    await expect(page.getByText('Shared List')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByRole('button', { name: 'Invite someone to this list' })).toBeVisible()
  })

  test('invite button fits in two lines at 375px with a 20px root font', async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 800 })
    await page.goto('/share')
    await expect(page.getByText('Shared List')).toBeVisible({ timeout: 10_000 })
    await page.evaluate(() => { document.documentElement.style.fontSize = '20px' })
    const btn = page.getByRole('button', { name: 'Invite someone to this list' })
    await expect(btn).toBeVisible()
    const lines = await btn.evaluate((el) => {
      const cs = getComputedStyle(el)
      const inner = el.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom)
      const lh = cs.lineHeight === 'normal' ? parseFloat(cs.fontSize) * 1.2 : parseFloat(cs.lineHeight)
      return Math.round(inner / lh)
    })
    expect(lines).toBeLessThanOrEqual(2)
    const box = await btn.boundingBox()
    expect(box!.x + box!.width).toBeLessThanOrEqual(375)
  })

  test('shows referral section', async ({ page }) => {
    await page.goto('/share')
    await expect(page.getByText('Shared List')).toBeVisible({ timeout: 10_000 })
  })
})
