import { test, expect, type Browser, type BrowserContext, type Page } from '@playwright/test'
import { addItemViaAPI, login, navigateTo } from './helpers'

// The household journey, as two or three different people live it: invite, join,
// and what each of them sees afterwards.
//
// Joining (or leaving) a household changes whose list a person is looking at. The
// list, the member names and the live stream that carries other people's changes
// must all follow, without a page refresh. Each person is a separate browser
// context, so they never share a cookie or a list.

const contexts: BrowserContext[] = []
test.afterEach(async () => {
  while (contexts.length) await contexts.pop()!.close().catch(() => {})
})

/** A new person, signed in, in a browser of their own. */
async function signedIn(browser: Browser, name: string): Promise<Page> {
  const context = await browser.newContext()
  contexts.push(context)
  const page = await context.newPage()
  await login(page, name)
  return page
}

/** Mint a household invite as this person; returns its code. */
async function mintInvite(page: Page): Promise<string> {
  const res = await page.request.post('/api/settings/invite', { data: {} })
  expect(res.status(), 'POST /api/settings/invite').toBe(200)
  return (await res.json()).code as string
}

/** The item names on this person's list, as the server sees it. */
async function listNames(page: Page): Promise<string[]> {
  const res = await page.request.get('/api/list')
  expect(res.status(), 'GET /api/list').toBe(200)
  return ((await res.json()) as { name: string }[]).map(item => item.name)
}

const joinDialog = (page: Page) => page.getByRole('dialog', { name: 'Join shared list' })
const joinButton = (page: Page) => joinDialog(page).getByRole('button', { name: /^Shop together/ })
const isStream = (url: string) => new URL(url).pathname === '/api/list/stream'

/** Open Sam's invite as Bea and be ready to tap: the prompt is up and its button works. */
async function openInvite(bea: Page, code: string) {
  await bea.goto('/join/' + code, { waitUntil: 'domcontentloaded' })
  await expect(joinButton(bea)).toBeEnabled({ timeout: 10_000 })
}

test.describe('after joining, the app follows the new household', () => {
  test('the joiner sees the shared list without a refresh', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')

    await openInvite(bea, code)
    await expect(bea.getByText('Milk', { exact: true })).toHaveCount(0)

    await joinButton(bea).click()

    // No reload: the list on screen switches to Sam's household list.
    await expect(bea.getByText('Milk', { exact: true })).toBeVisible({ timeout: 5_000 })
    // And the settings read behind it knows who she shares with now.
    const res = await bea.request.get('/api/settings')
    expect(((await res.json()) as { household_members: { name: string }[] }).household_members.map(m => m.name))
      .toEqual(['Sam Sharer'])
  })

  // Regression: QA pass 2026-12-13. Once the joiner had a list of her own, departments that
  // arrived by a reload (the join, a housemate's add) started collapsed and hid their items.
  test('items in departments new to the joiner show without a tap', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')
    await addItemViaAPI(bea, { name: 'Bananas', department: 'Produce' })

    await openInvite(bea, code)
    await expect(bea.getByText('Bananas', { exact: true })).toBeVisible()
    const reopened = bea.waitForResponse(res => isStream(res.url()), { timeout: 3_000 }).catch(() => null)
    await joinButton(bea).click()
    await expect(joinDialog(bea)).toHaveCount(0)
    await expect(bea.getByText('Milk', { exact: true })).toBeVisible({ timeout: 5_000 })
    await reopened
    await bea.waitForTimeout(500) // the server registers a stream just after it answers

    await addItemViaAPI(sam, { name: 'Coffee', department: 'Beverages' })
    await expect(bea.getByText('Coffee', { exact: true })).toBeVisible({ timeout: 5_000 })
  })

  test('what the household adds next arrives live, with no reload', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')

    await openInvite(bea, code)
    // The stream that opened before the join listens to Bea's old household. A new one,
    // opened after the join, is what carries Sam's changes.
    const reopened = bea.waitForResponse(res => isStream(res.url()), { timeout: 3_000 }).catch(() => null)
    await joinButton(bea).click()
    await expect(joinDialog(bea)).toHaveCount(0)
    await reopened
    await bea.waitForTimeout(500) // the server registers a stream just after it answers

    // Only a stream bound to Sam's household can carry this; it also brings Milk with it.
    await addItemViaAPI(sam, { name: 'Eggs', department: 'Dairy & Eggs' })
    await expect(bea.getByText('Eggs', { exact: true })).toBeVisible({ timeout: 5_000 })
    await expect(bea.getByText('Milk', { exact: true })).toBeVisible()
  })

  test('someone who was never invited sees none of it', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(sam, { name: 'Eggs', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')
    expect((await bea.request.post('/api/join', { data: { code } })).status()).toBe(200)
    expect(await listNames(bea)).toEqual(expect.arrayContaining(['Milk', 'Eggs']))

    const cora = await signedIn(browser, 'Cora Stranger')
    const names = await listNames(cora)
    expect(names).not.toContain('Milk')
    expect(names).not.toContain('Eggs')
    await expect(cora.getByText('Milk', { exact: true })).toHaveCount(0)
  })

  test('leaving returns to a solo view, and the list is refreshed at once', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')
    expect((await bea.request.post('/api/join', { data: { code } })).status()).toBe(200)

    await bea.goto('/share', { waitUntil: 'domcontentloaded' })
    await bea.getByRole('button', { name: 'Leave shared list' }).click()
    // The list is read again as part of leaving, not only when she next opens it.
    const reloaded = bea.waitForRequest(
      req => req.method() === 'GET' && new URL(req.url()).pathname === '/api/list',
      { timeout: 5_000 },
    )
    await bea.getByRole('alertdialog', { name: 'Leave shared list?' }).getByRole('button', { name: 'Leave' }).click()
    await reloaded

    // Back on her own list, with no reload of the page.
    await navigateTo(bea, 'Shopping List')
    await expect(bea.getByText('Milk', { exact: true })).toHaveCount(0)
    expect(await listNames(bea)).not.toContain('Milk')
  })
})

test.describe('who is getting what', () => {
  test('a housemate\'s claim shows a first name, your own says "You", and both fit a small phone with large text', async ({ browser }) => {
    const sam = await signedIn(browser, 'Maximilianusz Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    await addItemViaAPI(sam, { name: 'Eggs', department: 'Dairy & Eggs' })
    const code = await mintInvite(sam)
    const bea = await signedIn(browser, 'Bea Joiner')
    expect((await bea.request.post('/api/join', { data: { code } })).status()).toBe(200)

    const items = (await (await sam.request.get('/api/list')).json()) as { id: number; name: string }[]
    const idOf = (name: string) => items.find(item => item.name === name)!.id
    expect((await sam.request.patch(`/api/list/${idOf('Milk')}/claim`)).status()).toBe(200)
    expect((await bea.request.patch(`/api/list/${idOf('Eggs')}/claim`)).status()).toBe(200)

    await bea.setViewportSize({ width: 375, height: 667 })
    await bea.goto('/', { waitUntil: 'domcontentloaded' })
    await bea.addStyleTag({ content: 'html { font-size: 20px !important; }' })

    // The Edit button says who is getting each item; the badge is not read twice.
    const milk = bea.getByRole('button', { name: 'Edit Milk, Maximilianusz is getting this' })
    const eggs = bea.getByRole('button', { name: "Edit Eggs, you're getting this" })
    await expect(milk).toBeVisible({ timeout: 10_000 })
    await expect(eggs).toBeVisible()
    const milkBadge = milk.locator('xpath=following-sibling::*[1]').locator('[data-claim-badge]')
    const eggsBadge = eggs.locator('xpath=following-sibling::*[1]').locator('[data-claim-badge]')
    await expect(milkBadge).toHaveText('Maximilianus…')
    await expect(eggsBadge).toHaveText('You')
    await expect(milkBadge).toHaveAttribute('aria-hidden', 'true')

    // Nothing runs off a 375px screen at a 20px root, and the badge does not sit on the name.
    expect(await bea.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true)
    for (const [button, badge] of [[milk, milkBadge], [eggs, eggsBadge]] as const) {
      const b = await badge.boundingBox()
      const e = await button.boundingBox()
      expect(b).not.toBeNull()
      expect(e).not.toBeNull()
      expect(b!.x + b!.width).toBeLessThanOrEqual(375)
      expect(b!.x).toBeGreaterThanOrEqual(e!.x + e!.width - 1)
      expect(e!.width).toBeGreaterThan(40)
    }

    // Checked off, the item no longer says who is getting it.
    await bea.getByRole('button', { name: 'Check off Eggs' }).click()
    await expect(bea.getByRole('button', { name: 'Edit Eggs' })).toBeVisible()
    await expect(eggsBadge).toHaveCount(0)
    await expect(bea.locator('[data-claim-badge]', { hasText: 'You' })).toHaveCount(0)
  })
})
