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
