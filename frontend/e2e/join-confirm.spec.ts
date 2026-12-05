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
// A shared list's link works the same way for someone who is not signed in yet:
// the server shows the household invite only to a signed-in viewer, so the page
// says the list can be joined, the link's own code waits in storage through
// sign-in, and the invite is asked for once there is a session. Rally itself
// cannot be driven here; /auth/test-login stands in for it.

const LEAVE_LINE = "You'll leave your current household. Your own items come with you."
const RETRY_MESSAGE = 'Could not join right now. Try again.'
const EXPIRED_TOAST = 'This link has expired. Ask the sender to share again.'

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

/** A share link for this person's list. It carries their household invite, which only a signed-in viewer is shown. */
async function mintShareLink(page: Page): Promise<string> {
  const res = await page.request.post('/api/list/share', { data: {} })
  expect(res.status(), 'POST /api/list/share').toBe(201)
  return (await res.json()).code as string
}

/** Someone who is not signed in opens a share link and taps Join This List: the login screen is next. */
async function visitorTapsJoin(browser: Browser, shareCode: string): Promise<Page> {
  const context = await browser.newContext()
  contexts.push(context)
  const visitor = await context.newPage()
  await visitor.goto('/shared/' + shareCode, { waitUntil: 'domcontentloaded' })
  const join = visitor.getByRole('button', { name: 'Join This List' })
  await expect(join).toBeVisible({ timeout: 10_000 })
  await join.click()
  await expect(loginScreen(visitor)).toBeVisible({ timeout: 10_000 })
  return visitor
}

/** Sign in as test-login does (Rally cannot be driven here) and load the app; does not wait for the home screen. */
async function signInAs(page: Page, name: string): Promise<void> {
  const res = await page.request.post('/auth/test-login', { data: { name } })
  expect(res.status(), 'POST /auth/test-login').toBe(200)
  await page.goto('/', { waitUntil: 'domcontentloaded' })
}

const sharedLookup = (shareCode: string) => '**/api/shared/' + shareCode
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

test.describe('a share link still leads to the join prompt after sign-in', () => {
  test('a signed-out visitor taps Join This List, signs in, is asked, and the tap joins them', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const shareCode = await mintShareLink(sam)

    const context = await browser.newContext()
    contexts.push(context)
    const bea = await context.newPage()
    const posts = watchJoinPosts(bea)

    // The page says the list can be joined, though the server has not shown Bea the invite itself.
    await bea.goto('/shared/' + shareCode, { waitUntil: 'domcontentloaded' })
    await expect(bea.getByText("Join Sam Sharer's shopping list. Sign in to get started.")).toBeVisible({ timeout: 10_000 })
    const anonymous = await bea.evaluate(async code => (await fetch('/api/shared/' + code)).json(), shareCode)
    expect(anonymous.can_join).toBe(true)
    expect(anonymous.invite_code).toBeUndefined()

    await bea.getByRole('button', { name: 'Join This List' }).click()
    await expect(loginScreen(bea)).toBeVisible({ timeout: 10_000 })
    expect(await storedShareCode(bea)).toBe(shareCode)

    await signInAs(bea, 'Bea Joiner')

    // Asked, by name, and not moved: nothing has been posted and she shares no household yet.
    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    await expect(dialog.getByRole('heading', { name: 'Sam Sharer wants to shop together!' })).toBeVisible()
    await expect(joinButton(bea)).toBeEnabled()
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])
    // The invite was asked for once and is now the prompt; nothing is left waiting.
    expect(await bea.evaluate(() => [
      localStorage.getItem('groflo_share_code'), localStorage.getItem('groflo_share_invite'), localStorage.getItem('groflo_share_name'),
    ])).toEqual([null, null, null])

    await joinButton(bea).click()
    await expect(dialog).toHaveCount(0)
    expect(posts).toHaveLength(1)
    expect(Object.keys(JSON.parse(posts[0]))).toEqual(['code'])
    expect(await householdMembers(bea)).toEqual(['Sam Sharer'])
    // Sam's list is what she sees, with no reload.
    await expect(bea.getByText('Milk', { exact: true })).toBeVisible({ timeout: 5_000 })
  })

  test('Start my own list leaves the visitor on their own list and the invite unused', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)
    const cora = await signedIn(browser, 'Cora Later')
    const bea = await visitorTapsJoin(browser, shareCode)
    const posts = watchJoinPosts(bea)

    await signInAs(bea, 'Bea Joiner')
    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    await dialog.getByRole('button', { name: 'Start my own list' }).click()
    await expect(dialog).toHaveCount(0)
    expect(posts).toHaveLength(0)
    expect(await householdMembers(bea)).toEqual([])

    // Asked once: a reload does not ask again.
    await bea.reload({ waitUntil: 'domcontentloaded' })
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(dialog).toHaveCount(0)

    // The invite is still good: Cora, signed in, is shown it, and joins with it.
    const shown = await cora.request.get('/api/shared/' + shareCode)
    const invite = (await shown.json()).invite_code as string
    expect(invite).toBeTruthy()
    expect((await cora.request.post('/api/join', { data: { code: invite } })).status()).toBe(200)
    expect(await householdMembers(cora)).toEqual(['Sam Sharer'])
  })

  test('a link that has expired meanwhile says so once, and lands on home with no prompt', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)
    const bea = await visitorTapsJoin(browser, shareCode)
    // It was good when she opened it; by the time she is signed in it has expired.
    await bea.route(sharedLookup(shareCode), route => route.fulfill({
      status: 410, contentType: 'application/json', body: JSON.stringify({ error: 'This share link has expired' }),
    }))

    await signInAs(bea, 'Bea Joiner')
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(pennyBar(bea)).toContainText(EXPIRED_TOAST, { timeout: 10_000 })
    await expect(joinDialog(bea)).toHaveCount(0)
    expect(await storedShareCode(bea)).toBeNull()

    // Said once: the code is spent, so the next load neither asks nor says it again.
    await bea.reload({ waitUntil: 'domcontentloaded' })
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(pennyBar(bea)).not.toContainText('This link has expired')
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

  test('a slow answer keeps the loading screen up: the login screen never shows, and the prompt appears once', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)
    const bea = await visitorTapsJoin(browser, shareCode)

    // Record whether the login screen is ever put on the page from here on.
    await bea.addInitScript(() => {
      const seen = window as unknown as { __sawLogin?: boolean }
      const isLogin = (node: Node) =>
        node instanceof Element && (node.matches('[data-testid="login-screen"]') || node.querySelector('[data-testid="login-screen"]') !== null)
      new MutationObserver(records => {
        for (const record of records) record.addedNodes.forEach(node => { if (isLogin(node)) seen.__sawLogin = true })
      }).observe(document, { childList: true, subtree: true })
    })
    let lookups = 0
    await bea.route(sharedLookup(shareCode), async route => {
      lookups += 1
      await new Promise(resolve => setTimeout(resolve, 1000))
      await route.continue()
    })

    await signInAs(bea, 'Bea Joiner')
    await expect(bea.getByText('Loading…')).toBeVisible({ timeout: 10_000 })
    const dialog = joinDialog(bea)
    await expect(dialog).toBeVisible({ timeout: 10_000 })
    expect(lookups).toBe(1)
    expect(await bea.evaluate(() => (window as unknown as { __sawLogin?: boolean }).__sawLogin === true)).toBe(false)

    // One prompt, and it stays one.
    await bea.waitForTimeout(500)
    await expect(dialog).toHaveCount(1)
    await expect(loginScreen(bea)).toHaveCount(0)
  })

  test('a lookup that could not be made is tried again at the next load, and the prompt appears then', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)
    const bea = await visitorTapsJoin(browser, shareCode)

    let lookups = 0
    await bea.route(sharedLookup(shareCode), async route => {
      lookups += 1
      if (lookups === 1) await route.fulfill({ status: 503, contentType: 'application/json', body: '{"error":"unavailable"}' })
      else await route.continue()
    })

    await signInAs(bea, 'Bea Joiner')
    await expect(homeInput(bea)).toBeVisible({ timeout: 10_000 })
    await expect(joinDialog(bea)).toHaveCount(0)
    // The invite is not lost: the code is still waiting.
    expect(await storedShareCode(bea)).toBe(shareCode)

    await bea.reload({ waitUntil: 'domcontentloaded' })
    await expect(joinDialog(bea).getByRole('heading', { name: 'Sam Sharer wants to shop together!' })).toBeVisible({ timeout: 10_000 })
    expect(lookups).toBe(2)
    expect(await storedShareCode(bea)).toBeNull()
  })

  test('nothing joins the visitor before the tap, even once signed in', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    await addItemViaAPI(sam, { name: 'Milk', department: 'Dairy & Eggs' })
    const shareCode = await mintShareLink(sam)
    const bea = await visitorTapsJoin(browser, shareCode)
    const posts = watchJoinPosts(bea)

    await signInAs(bea, 'Bea Joiner')
    await expect(joinButton(bea)).toBeEnabled({ timeout: 10_000 })
    expect(await householdMembers(bea)).toEqual([])
    // Her own list, not Sam's: Milk is not on it.
    await expect(bea.getByText('Milk', { exact: true })).toHaveCount(0)
    expect(posts).toHaveLength(0)
  })
})

test.describe('a shared device and a share link', () => {
  test('a link that could not be checked is forgotten at sign-out, and the next person is not asked', async ({ browser }) => {
    const sam = await signedIn(browser, 'Sam Sharer')
    const shareCode = await mintShareLink(sam)

    // Una taps Join This List signed out; the lookup after her sign-in fails, so the code is kept.
    const device = await visitorTapsJoin(browser, shareCode)
    await device.route(sharedLookup(shareCode), route => route.fulfill({
      status: 503, contentType: 'application/json', body: '{"error":"unavailable"}',
    }))
    await login(device, 'Una Previous')
    expect(await storedShareCode(device)).toBe(shareCode)

    await signOutViaMenu(device)
    await expect(loginScreen(device)).toBeVisible({ timeout: 10_000 })
    expect(await storedShareCode(device)).toBeNull()

    // Bea signs in on the same device, and the lookup works again: no question, no move.
    await device.unroute(sharedLookup(shareCode))
    const posts = watchJoinPosts(device)
    await login(device, 'Bea Next')
    await expect(joinDialog(device)).toHaveCount(0)
    expect(posts).toHaveLength(0)
    expect(await householdMembers(device)).toEqual([])
  })
})
