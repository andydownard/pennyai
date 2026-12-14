import { test, expect, type Page, type Request } from '@playwright/test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QRCodeSVG } from 'qrcode.react'
import { homeInput, login } from './helpers'

// These tests mock API replies with page.route. Once the service worker takes control
// of the page (skipWaiting + clients.claim), requests pass through it and the mock is
// sometimes missed, so a mocked /api/list/parse reached the real server and Penny said
// "I couldn't do that" (CI flake on PRs 160 and 170). Same as the other mocking specs.
test.use({ serviceWorkers: 'block' })

// The "Invite your household" sheet's QR code carries the household join link,
// the same link its button shares. It used to carry a Share & Earn referral
// link, so a scan never joined anyone. Minting a join link is a server mutation
// (an invites row, counted against the daily invite limit), so the sheet mints
// one when it opens and the button reuses it: one POST per sheet.

const isInvitePost = (req: Request) =>
  req.method() === 'POST' && new URL(req.url()).pathname === '/api/settings/invite'

function watchInvitePosts(page: Page): Request[] {
  const seen: Request[] = []
  page.on('request', req => { if (isInvitePost(req)) seen.push(req) })
  return seen
}

/**
 * The dark cells of the QR code qrcode.react draws for value, with the sheet's
 * settings, as "x,y" over the whole grid (margin included), and the grid size.
 * Its SVG path lists each run of dark cells as M<x> <y>h<len>.
 */
function expectedCells(value: string): { cells: Set<string>; numCells: number } {
  const svg = renderToStaticMarkup(createElement(QRCodeSVG, { value, level: 'M', marginSize: 2 }))
  const numCells = Number(svg.match(/viewBox="0 0 (\d+) \d+"/)![1])
  const paths = [...svg.matchAll(/ d="([^"]+)"/g)].map(m => m[1])
  const dark = paths[paths.length - 1]
  const cells = new Set<string>()
  for (const m of dark.matchAll(/M(\d+)[ ,](\d+)\s*h(\d+)/g)) {
    const [x, y, len] = [Number(m[1]), Number(m[2]), Number(m[3])]
    for (let i = 0; i < len; i++) cells.add(`${x + i},${y}`)
  }
  return { cells, numCells }
}

/** The dark cells of the QR canvas on the page, sampled at each cell's centre. */
async function drawnCells(page: Page, numCells: number): Promise<Set<string>> {
  const dark = await page.getByTestId('invite-qr').evaluate((el, n) => {
    const canvas = el as HTMLCanvasElement
    const ctx = canvas.getContext('2d')!
    const { data } = ctx.getImageData(0, 0, canvas.width, canvas.height)
    const cell = canvas.width / n
    const out: string[] = []
    for (let y = 0; y < n; y++) {
      for (let x = 0; x < n; x++) {
        const px = Math.floor((x + 0.5) * cell)
        const py = Math.floor((y + 0.5) * cell)
        if (data[(py * canvas.width + px) * 4 + 3] > 128) out.push(`${x},${y}`)
      }
    }
    return out
  }, numCells)
  return new Set(dark)
}

test.describe('invite sheet QR', () => {
  test('encodes the household join link, minted once per sheet; the button shares the same link', async ({ page, context }) => {
    await context.grantPermissions(['clipboard-read', 'clipboard-write'])
    await login(page)
    const posts = watchInvitePosts(page)

    await page.goto('/share')
    const open = page.getByRole('button', { name: 'Invite someone to this list' })
    await expect(open).toBeVisible({ timeout: 10_000 })

    const minted = page.waitForResponse(res => isInvitePost(res.request()))
    await open.click()
    const res = await minted
    expect(res.status()).toBe(200)
    const link = (await res.json()).link as string
    expect(new URL(link).pathname).toMatch(/^\/join\/[0-9a-f]{32}$/)

    const qr = page.getByTestId('invite-qr')
    await expect(qr).toBeVisible()
    // The canvas draws exactly the QR code for the minted join link.
    const want = expectedCells(link)
    const got = await drawnCells(page, want.numCells)
    expect(got.size).toBe(want.cells.size)
    expect([...got].filter(c => !want.cells.has(c))).toEqual([])

    // The sheet's button shares that same link; it mints nothing more.
    await page.getByRole('button', { name: 'Invite your household' }).click()
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(link)
    expect(posts).toHaveLength(1)
  })

  // Regression: QA pass 2026-12-13. Penny's invite buttons on the list ("Yes, invite them" after
  // the third item, and "Invite" after "share with my wife") opened a sheet that only the Share &
  // Earn screen drew, so the tap minted an invite and showed nothing.
  test("Penny's Invite button on the list opens the invite sheet over the list", async ({ page }) => {
    await login(page)
    // The command parser needs the AI provider, which this suite has none of: answer the way the
    // server does for "share with my wife" (handlers_parse_commands.go, case "share").
    await page.route('**/api/list/parse', route => route.fulfill({
      status: 201,
      contentType: 'application/json',
      body: JSON.stringify({ action: 'share', items: [], skipped: [], added: 0, message: 'Tap below to send her an invite!' }),
    }))
    const minted = page.waitForResponse(res => isInvitePost(res.request()))
    await homeInput(page).fill('share with my wife')
    await homeInput(page).press('Enter')
    await page.getByRole('region', { name: 'Penny' }).getByRole('button', { name: 'Invite', exact: true }).click()
    expect((await minted).status()).toBe(200)
    await expect(page.getByRole('dialog', { name: 'Invite your household' })).toBeVisible()
    await expect(page.getByTestId('invite-qr')).toBeVisible()
    await expect(page).toHaveURL(/\/$/)
  })

  // PR 167 review #3: the invite sheet is a modal like the others. Escape closes it, Back closes
  // it (and only it), and it never follows the shopper to another screen.
  test('Escape and Back close the invite sheet, and it never follows you to the list', async ({ page }) => {
    await login(page)
    await page.goto('/share')
    const open = page.getByRole('button', { name: 'Invite someone to this list' })
    const qr = page.getByTestId('invite-qr')
    await expect(open).toBeVisible({ timeout: 10_000 })

    await open.click()
    await expect(page.getByRole('dialog', { name: 'Invite your household' })).toBeVisible()
    await expect(qr).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(qr).toBeHidden()

    await open.click()
    await expect(qr).toBeVisible()
    await page.goBack()
    await expect(qr).toBeHidden()
    await expect(page).toHaveURL(/\/share$/)
    await page.goBack()
    await expect(page).toHaveURL(/\/$/)
    await expect(qr).toHaveCount(0)
  })

  // PR 167 review #4: a failed invite says so inside the sheet (it covers Penny's own message),
  // and Try again mints the link.
  test('a failed invite shows the error and Try again inside the sheet', async ({ page }) => {
    await login(page)
    let fail = true
    await page.route('**/api/settings/invite', route => fail
      ? route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":"unavailable"}' })
      : route.continue())
    await page.goto('/share')
    await page.getByRole('button', { name: 'Invite someone to this list' }).click({ timeout: 10_000 })
    const sheet = page.getByRole('dialog', { name: 'Invite your household' })
    await expect(sheet.getByRole('alert')).toContainText("Couldn't create invite link")
    fail = false
    await sheet.getByRole('button', { name: 'Try again' }).click()
    await expect(page.getByTestId('invite-qr')).toBeVisible()
    await expect(sheet.getByRole('alert')).toHaveCount(0)
  })

  test('closing and reopening the sheet without sharing mints nothing new', async ({ page }) => {
    await login(page)
    const posts = watchInvitePosts(page)
    await page.goto('/share')
    const open = page.getByRole('button', { name: 'Invite someone to this list' })
    await expect(open).toBeVisible({ timeout: 10_000 })

    await open.click()
    await expect(page.getByTestId('invite-qr')).toBeVisible()
    await page.mouse.click(10, 10) // the backdrop closes the sheet
    await expect(page.getByTestId('invite-qr')).toBeHidden()
    await open.click()
    await expect(page.getByTestId('invite-qr')).toBeVisible()
    expect(posts).toHaveLength(1)
  })
})
