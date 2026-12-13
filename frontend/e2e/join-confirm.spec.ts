import { test, expect, type Browser, type BrowserContext, type Page } from '@playwright/test'
import { addItemViaAPI, homeInput, login, loginScreen, signOutViaMenu } from './helpers'

// A household invite asks before it moves anyone.
//
// Opening a /join/<code> link (or a shared list's join link) used to join the
// person at once, out of the household they were in, with no question asked. The
// prompt now asks first, warns someone who would leave a household, and keeps the
// invite when the network lets them down. Each person is a separate browser
// context, so they never share a cookie or a list.
//
// A shared list's link is different (FIX_LIST row 6): it is a frozen, view-only
// copy of the list and never carries a household invite, for anyone. Joining a
// household is only through the /join/<code> invite.

const LEAVE_LINE = "You'll leave your current household. Your own items come with you."
const RETRY_MESSAGE = 'Could not join right now. Try again.'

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

/** The names of the other people in this person's household. */
async function householdMembers(page: Page): Promise<string[]> {
  const res = await page.request.get('/api/settings')
  expect(res.status(), 'GET /api/settings').toBe(200)
  const body = (await res.json()) as { household_members: { name: string }[] }
  return body.household_members.map(m => m.name)
}

/** The bodies of every POST /api/join this page makes from now on. */
function watchJoinPosts(page: Page): string[] {
  const bodies: string[] = []
  page.on('request', req => {
    if (req.method() === 'POST' && new URL(req.url()).pathname === '/api/join') bodies.push(req.postData() ?? '')
  })
  return bodies
}

/** A share link for this person's list: a frozen, view-only copy with no household invite. */
async function mintShareLink(page: Page): Promise<string> {
  const res = await page.request.post('/api/list/share', { data: {} })
  expect(res.status(), 'POST /api/list/share').toBe(201)
  const body = await res.json()
  expect(body.invite_code, 'a share never returns an invite').toBeUndefined()
  return body.code as string
}

const storedShareCode = (page: Page) => page.evaluate(() => localStorage.getItem('groflo_share_code'))
const pennyBar = (page: Page) => page.getByRole('region', { name: 'Penny' })

const joinDialog = (page: Page) => page.getByRole('dialog', { name: 'Join shared list' })
const joinButton = (page: Page) => joinDialog(page).getByRole('button', { name: /^Shop together/ })

test.describe('a /join link asks first', () => {
  test('visiting the link joins no one; tapping Shop together does, once', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const bea = await signedIn(browser, 'Bea Joiner')
    const cora = await signedIn(browser, 'Cora Later')
    const code = await mintInvite(sam)
    const posts = watchJoinPosts(bea)

    await bea.goto('/join/' + code, { waitUntil: 'domcontentloaded' })

    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    await expect(joinButton(bea)).toBeEnabled()
    // Bea has been asked, and nothing has happened to her yet.
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])
    // She has no household to leave, so she is not told she will leave one.
    await expect(dialog.getByText(/leave your current household/)).toHaveCount(0)
    await expect(dialog.getByRole('button', { name: 'Start my own list' })).toBeVisible()

    await joinButton(bea).click()
    await expect(dialog).toHaveCount(0)
    expect(posts).toHaveLength(1)
    expect(JSON.parse(posts[0])).toEqual({ code })
    expect(await householdMembers(bea)).toEqual(['Sam Sharer'])

    // The invite is spent: nobody else gets in on it.
    const again = await cora.request.post('/api/join', { data: { code } })
    expect(again.status()).toBe(410)
  })

  test('Start my own list joins no one and leaves the invite unused', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const bea = await signedIn(browser, 'Bea Joiner')
    const cora = await signedIn(browser, 'Cora Later')
    const code = await mintInvite(sam)
    const posts = watchJoinPosts(bea)

    await bea.goto('/join/' + code, { waitUntil: 'domcontentloaded' })
    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    await dialog.getByRole('button', { name: 'Start my own list' }).click()
    await expect(dialog).toHaveCount(0)

    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])
    expect(await bea.evaluate(() => localStorage.getItem('groflo_join_code'))).toBeNull()

    // Asked once: a reload does not ask again.
    await bea.reload({ waitUntil: 'domcontentloaded' })
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(dialog).toHaveCount(0)

    // The invite is still good: another person joins with it.
    const res = await cora.request.post('/api/join', { data: { code } })
    expect(res.status()).toBe(200)
    expect(await householdMembers(cora)).toEqual(['Sam Sharer'])
  })

  test('a failed join keeps the dialog and the invite, and the next tap works', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const bea = await signedIn(browser, 'Bea Joiner')
    const code = await mintInvite(sam)

    let attempts = 0
    await bea.route('**/api/join', async route => {
      attempts += 1
      if (attempts === 1) await route.abort('failed')
      else await route.continue()
    })

    await bea.goto('/join/' + code, { waitUntil: 'domcontentloaded' })
    const dialog = joinDialog(bea)
    await expect(joinButton(bea)).toBeEnabled({ timeout: 10_000 })
    await joinButton(bea).click()

    // She is told, where she is looking, and the invite is still hers.
    await expect(dialog.getByRole('alert')).toHaveText(RETRY_MESSAGE)
    await expect(dialog).toBeVisible()
    expect(await bea.evaluate(() => localStorage.getItem('groflo_join_code'))).toBe(code)
    expect(await householdMembers(bea)).toEqual([])
    await expect(joinButton(bea)).toBeEnabled()

    await joinButton(bea).click()
    await expect(dialog).toHaveCount(0)
    expect(attempts).toBe(2)
    expect(await householdMembers(bea)).toEqual(['Sam Sharer'])
    expect(await bea.evaluate(() => localStorage.getItem('groflo_join_code'))).toBeNull()
  })

  test('someone who shares a household is warned before the button works, and the dialog fits at large text', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const cora = await signedIn(browser, 'Cora Current')
    const bea = await signedIn(browser, 'Bea Joiner')

    // Bea already shares a household with Cora.
    const coraCode = await mintInvite(cora)
    expect((await bea.request.post('/api/join', { data: { code: coraCode } })).status()).toBe(200)
    expect(await householdMembers(bea)).toEqual(['Cora Current'])

    const samCode = await mintInvite(sam)
    const posts = watchJoinPosts(bea)
    // Hold the settings reply back so the wait is long enough to see.
    await bea.route('**/api/settings', async route => {
      await new Promise(resolve => setTimeout(resolve, 1500))
      await route.continue()
    })

    await bea.goto('/join/' + samCode, { waitUntil: 'domcontentloaded' })
    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    // Not yet known whether Bea would leave a household: the button cannot be tapped.
    await expect(joinButton(bea)).toBeDisabled()
    expect(posts).toHaveLength(0)

    // The warning arrives first, and only then the button works.
    await expect(dialog.getByText(LEAVE_LINE)).toBeVisible({ timeout: 10_000 })
    await expect(joinButton(bea)).toBeEnabled()
    await expect(dialog.getByRole('button', { name: 'Keep my current list' })).toBeVisible()
    await expect(dialog.getByRole('button', { name: 'Start my own list' })).toHaveCount(0)
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual(['Cora Current'])

    // A small phone and large text: both buttons stay on screen and nothing is clipped.
    await bea.setViewportSize({ width: 375, height: 667 })
    await bea.addStyleTag({ content: 'html { font-size: 20px !important; }' })
    const box = await dialog.boundingBox()
    expect(box).not.toBeNull()
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(375)
    expect(box!.y).toBeGreaterThanOrEqual(0)
    expect(box!.y + box!.height).toBeLessThanOrEqual(667)
    expect(await dialog.evaluate(el => el.scrollHeight <= el.clientHeight)).toBe(true)
    expect(await bea.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true)
    for (const name of [/^Shop together/, 'Keep my current list']) {
      const button = dialog.getByRole('button', { name })
      const b = await button.boundingBox()
      expect(b, String(name)).not.toBeNull()
      expect(b!.height, `${name} is a 48px target`).toBeGreaterThanOrEqual(48)
      expect(b!.x).toBeGreaterThanOrEqual(0)
      expect(b!.x + b!.width).toBeLessThanOrEqual(375)
      expect(b!.y + b!.height).toBeLessThanOrEqual(667)
    }

    // She was warned, so the tap confirms the leave, and the move happens once.
    await joinButton(bea).click()
    await expect(dialog).toHaveCount(0)
    expect(posts).toHaveLength(1)
    expect(JSON.parse(posts[0])).toEqual({ code: samCode, confirm_leave: true })
    expect(await householdMembers(bea)).toEqual(['Sam Sharer'])
    // Cora is on her own list now; Bea's old household is not Bea's any more.
    expect(await householdMembers(cora)).toEqual([])
  })
})

test.describe('a shared device', () => {
  test('an invite left in storage is gone after sign-out, and the next person is not asked or moved', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const code = await mintInvite(sam)

    // Una uses the device, and an invite link is waiting in its storage.
    const context = await browser.newContext()
    contexts.push(context)
    const device = await context.newPage()
    await login(device, 'Una Previous')
    await device.evaluate(c => localStorage.setItem('groflo_join_code', c), code)

    await signOutViaMenu(device)
    await expect(loginScreen(device)).toBeVisible({ timeout: 10_000 })
    expect(await device.evaluate(() => localStorage.getItem('groflo_join_code'))).toBeNull()

    // Bea signs in on the same device: no question, no move.
    const posts = watchJoinPosts(device)
    await login(device, 'Bea Next')
    await expect(joinDialog(device)).toHaveCount(0)
    expect(posts).toHaveLength(0)
    expect(await householdMembers(device)).toEqual([])
  })
})

// A list share link is a frozen, view-only copy (FIX_LIST row 6, Build
// requirement 1). It never carries a household invite, for anyone: joining is
// only through the explicit /join/<code> invite above, which still asks first.
test.describe('a share link is a view-only copy', () => {
  test('it shows the list as it was when shared, with no Join button, for every viewer', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const shareCode = await mintShareLink(sam)
    // Added after the share: never part of the copy.
    await addItemViaAPI(sam, { name: 'Birthday Cake', department: 'Bakery & Deli' })

    const context = await browser.newContext()
    contexts.push(context)
    const visitor = await context.newPage()
    const bea = await signedIn(browser, 'Bea Viewer')
    const posts = watchJoinPosts(bea)

    for (const page of [visitor, bea]) {
      await page.goto('/shared/' + shareCode, { waitUntil: 'domcontentloaded' })
      await expect(page.getByText('Milk', { exact: true })).toBeVisible({ timeout: 10_000 })
      await expect(page.getByText('Birthday Cake', { exact: true })).toHaveCount(0)
      await expect(page.getByRole('button', { name: 'Join This List' })).toHaveCount(0)
      await expect(page.getByText(/^Join .* shopping list/)).toHaveCount(0)
      await expect(joinDialog(page)).toHaveCount(0)

      // The server's answer is the same read-only copy for a visitor and for someone signed in.
      const body = await page.evaluate(async code => (await fetch('/api/shared/' + code)).json(), shareCode)
      expect(Object.keys(body).sort()).toEqual(['expires_at', 'items', 'sharer_name'])
      expect(body.items.map((i: { name: string }) => i.name)).toEqual(['Milk'])
    }

    // Seeing the list joined no one.
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])
    expect(await householdMembers(sam)).toEqual([])
  })

  test('a share code left in storage by an older link finds no invite and is spent without a prompt', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)
    const bea = await signedIn(browser, 'Bea Joiner')
    const posts = watchJoinPosts(bea)
    await bea.evaluate(code => localStorage.setItem('groflo_share_code', code), shareCode)

    await bea.reload({ waitUntil: 'domcontentloaded' })
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(joinDialog(bea)).toHaveCount(0)
    expect(await storedShareCode(bea)).toBeNull()
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])
  })

  test('a code the server does not know is spent without a word', async ({ browser }) => {
    const bea = await signedIn(browser, 'Bea Joiner')
    const unknown = '0123456789abcdef0123456789abcdef'
    await bea.evaluate(code => localStorage.setItem('groflo_share_code', code), unknown)

    const answered = bea.waitForResponse(res => new URL(res.url()).pathname === '/api/shared/' + unknown)
    await bea.reload({ waitUntil: 'domcontentloaded' })
    expect((await answered).status()).toBe(404)

    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(joinDialog(bea)).toHaveCount(0)
    await expect(pennyBar(bea)).not.toContainText('This link has expired')
    expect(await storedShareCode(bea)).toBeNull()
  })

  test('the household invite still asks before leaving a household, and joins on the tap', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const cora = await signedIn(browser, 'Cora Current')
    const bea = await signedIn(browser, 'Bea Joiner')
    await mintShareLink(sam) // a share alongside changes nothing about the invite path

    const coraCode = await mintInvite(cora)
    expect((await bea.request.post('/api/join', { data: { code: coraCode } })).status()).toBe(200)

    // The server itself asks first when the leave is not confirmed.
    const samCode = await mintInvite(sam)
    const unconfirmed = await bea.request.post('/api/join', { data: { code: samCode } })
    expect(unconfirmed.status()).toBe(409)
    expect((await unconfirmed.json()).needs_confirm).toBe(true)
    expect(await householdMembers(bea)).toEqual(['Cora Current'])

    const posts = watchJoinPosts(bea)
    await bea.goto('/join/' + samCode, { waitUntil: 'domcontentloaded' })
    const dialog = joinDialog(bea)
    await expect(dialog.getByText(LEAVE_LINE)).toBeVisible({ timeout: 10_000 })
    await joinButton(bea).click()
    await expect(dialog).toHaveCount(0)
    expect(posts).toHaveLength(1)
    expect(JSON.parse(posts[0])).toEqual({ code: samCode, confirm_leave: true })
    expect(await householdMembers(bea)).toEqual(['Sam Sharer'])
  })
})
