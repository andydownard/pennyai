// FE-16: when /api/list/parse fails, Penny never prints the server's own words.
//
// Before: any non-OK reply (other than 401 and 429) was typed as
// "Something went wrong — <server error or 'Error <status>'>", which could say
// "AI parsing not configured" (against the vocabulary rules) or "Error 502".
// Now Penny types one fixed line, true for every kind of request the box takes
// (adds, edits, removals, questions); the detail goes to the console only.
//
// Panel conditions for FE-16 (Customer Panel and Product Team, 2026-12-02) are
// each pinned by a test below. The 429 line and the offline line are guards.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useChatState } from './useChatState'
import type { ListItem } from '../components/ItemRow'

vi.mock('../api', () => ({ fetchAction: vi.fn(), fetchAPI: vi.fn() }))
vi.mock('../analytics', () => ({ track: vi.fn() }))
vi.mock('../ab', () => ({ trackEvent: vi.fn() }))

import { fetchAction, fetchAPI } from '../api'

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type Any = any

const FAILED_LINE = "I couldn't do that. Try again?"
const RATE_LIMIT_LINE = 'Hold on — give it a minute and try again.'
const OFFLINE_LINE = "Couldn't connect — check your connection and try again."

function makeOptions(over: Record<string, unknown> = {}) {
  const opts = {
    items: [] as ListItem[],
    setItems: vi.fn(),
    sortItems: vi.fn((a: ListItem[]) => a),
    setExpandedDepts: vi.fn(),
    setNewItemIds: vi.fn(),
    newItemTimerRef: { current: null } as { current: ReturnType<typeof setTimeout> | null },
    deptRefs: { current: {} } as { current: Record<string, HTMLDivElement | null> },
    reloadList: vi.fn(() => Promise.resolve()),
    handleClearList: vi.fn(() => Promise.resolve()),
    setLastAdded: vi.fn(),
    setLastSkipped: vi.fn(),
    hasReviewedRef: { current: true },
    pennyDisambig: [] as Any[],
    setPennyDisambig: vi.fn(),
    pennyDisambigIndex: 0,
    setPennyDisambigIndex: vi.fn(),
    setSwapsByItemId: vi.fn(),
    advanceDisambig: vi.fn(),
    handleBrandPick: vi.fn(() => Promise.resolve()),
    setShowReviewSheet: vi.fn(),
    settingsFirstName: 'Sam',
    setSettingsFirstName: vi.fn(),
    settingsLastName: '',
    setSettingsLastName: vi.fn(),
    settingsEmail: 'sam@example.com',
    handleOpenInviteSheet: vi.fn(),
    loginCount: 5,
    handleSessionExpired: vi.fn(),
    handleLoadSavedList: vi.fn(() => Promise.resolve()),
    showToast: vi.fn(),
    setScreen: vi.fn(),
    pendingImages: [] as string[],
    setPendingImages: vi.fn(),
    setFloatingLabels: vi.fn(),
    setShowDoneToast: vi.fn(),
    setShowFireworks: vi.fn(),
    receiptInputRef: { current: null } as Any,
    setEarningsTotalCents: vi.fn(),
    ...over,
  }
  // The real App keeps pending photos in state. Mirror that, so the Try again
  // button can be seen putting them back for the retry to read.
  opts.setPendingImages = vi.fn((v: string[]) => { opts.pendingImages = v })
  return opts
}

function setup(over: Record<string, unknown> = {}) {
  const opts = makeOptions(over)
  const hook = renderHook(() => useChatState(opts as Any))
  return { opts, ...hook }
}

const jsonRes = (status: number, body: unknown) =>
  ({ status, ok: status >= 200 && status < 300, json: () => Promise.resolve(body) }) as Response
const noBody = (status: number) =>
  ({ status, ok: false, json: () => Promise.reject(new SyntaxError('Unexpected end of JSON input')) }) as Response

let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  vi.useFakeTimers()
  vi.mocked(fetchAPI).mockResolvedValue(null)
  vi.mocked(fetchAction).mockResolvedValue({ ok: true, status: 200 })
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const typeOut = (msg: string) => act(() => { vi.advanceTimersByTime(25 * msg.length + 50) })
// Long enough for any line Penny could type, so a wrong (longer) line is read whole.
const settle = () => act(() => { vi.advanceTimersByTime(5_000) })
const run = (fn: () => void) => act(() => { fn() })

async function send(r: { current: ReturnType<typeof useChatState> }, text: string) {
  act(() => r.current.setChatText(text))
  await act(async () => { await r.current.handleSendChat() })
}

// What Penny finally says after a send that fails.
async function failedLine(res: Response, text = 'milk') {
  fetchMock.mockResolvedValue(res)
  const hook = setup()
  await send(hook.result, text)
  settle()
  return { ...hook, line: hook.result.current.homePennyText }
}

describe('a failed parse request: Penny types one fixed line', () => {
  it.each([
    ['500 with an error body', () => jsonRes(500, { error: 'AI parsing not configured' })],
    ['502 with no JSON body', () => noBody(502)],
    ['503 with an error body', () => jsonRes(503, { error: 'AI parsing not configured' })],
  ])('%s: the line is exactly "I couldn\'t do that. Try again?"', async (_name, mk) => {
    const { line } = await failedLine(mk())
    expect(line).toBe(FAILED_LINE)
  })

  it.each([400, 403, 404, 413, 500, 502, 503, 504])('status %i with no body gets the same line', async status => {
    const { line } = await failedLine(noBody(status))
    expect(line).toBe(FAILED_LINE)
  })

  it('offers exactly one button, Try again', async () => {
    const { result } = await failedLine(jsonRes(503, { error: 'AI parsing not configured' }))
    expect(result.current.homePennyBtns.map(b => b.label)).toEqual(['Try again'])
  })

  // Two acts, as in the suite's other in-flight tests, so the "loading" render
  // really happens and the ghost row is really on screen before the failure.
  it('releases the box, clears the ghost row and leaves the list alone', async () => {
    let resolve: (r: Response) => void = () => {}
    fetchMock.mockReturnValue(new Promise<Response>(r => { resolve = r }))
    const { result, opts } = setup()
    act(() => result.current.setChatText('milk'))
    let p: Promise<void> = Promise.resolve()
    await act(async () => { p = result.current.handleSendChat() })
    expect(result.current.chatLoading).toBe(true)
    expect(result.current.pendingAdds).toEqual(['milk'])
    await act(async () => { resolve(jsonRes(500, { error: 'boom' })); await p })
    expect(result.current.chatLoading).toBe(false)
    expect(result.current.pendingAdds).toEqual([])
    expect(opts.setItems).not.toHaveBeenCalled()
    expect(opts.showToast).not.toHaveBeenCalled()
  })

  // The line must be true for requests that are not adds: "remove milk",
  // "check eggs" and questions all go through /api/list/parse too.
  it.each(['milk', 'remove milk', 'check eggs', 'do I need eggs?', 'clear my list'])(
    'the same neutral line for "%s"',
    async text => {
      const { line } = await failedLine(jsonRes(500, { error: 'x' }), text)
      expect(line).toBe(FAILED_LINE)
      expect(line.toLowerCase()).not.toContain('add')
    },
  )
})

describe('a failed parse request: nothing the server said reaches Penny\'s voice', () => {
  it.each([
    ['500 AI parsing not configured', () => jsonRes(500, { error: 'AI parsing not configured' })],
    ['503 AI parsing not configured', () => jsonRes(503, { error: 'AI parsing not configured' })],
    ['502 with a non-JSON body', () => noBody(502)],
    ['400 Invalid request body', () => jsonRes(400, { error: 'Invalid request body' })],
    ['400 Request too large', () => jsonRes(400, { error: 'Request too large' })],
    ['500 with a stack-like message', () => jsonRes(500, { error: 'pq: relation "users" does not exist' })],
  ])('%s: no AI, configured, Error, Invalid, status number or old line', async (_name, mk) => {
    const { line } = await failedLine(mk())
    expect(line).not.toContain('AI')
    expect(line).not.toMatch(/\bAI\b/i)
    expect(line).not.toMatch(/configured/i)
    expect(line).not.toMatch(/error/i)
    expect(line).not.toMatch(/invalid/i)
    expect(line).not.toMatch(/too large/i)
    expect(line).not.toMatch(/\d/)
    expect(line).not.toMatch(/something went wrong/i)
    expect(line).not.toMatch(/pq:|relation/i)
  })

  // The detail is for support: the console still gets the status and the text.
  it('console.error still records the status and the server text', async () => {
    await failedLine(jsonRes(500, { error: 'AI parsing not configured' }))
    expect(console.error).toHaveBeenCalledWith('[penny] parse failed:', 500, 'AI parsing not configured')
  })

  it('console.error records "Error <status>" when the server sent no text', async () => {
    await failedLine(noBody(502))
    expect(console.error).toHaveBeenCalledWith('[penny] parse failed:', 502, 'Error 502')
  })

  it('console.error records a 503 too', async () => {
    await failedLine(jsonRes(503, { error: 'AI parsing not configured' }))
    expect(console.error).toHaveBeenCalledWith('[penny] parse failed:', 503, 'AI parsing not configured')
  })
})

describe('a failed parse request: Try again', () => {
  it('puts the same text and the same photos back and sends exactly one more request', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes(503, { error: 'AI parsing not configured' }))
      .mockResolvedValueOnce(jsonRes(200, { action: 'add', items: [] }))
    const images = ['data:image/png;base64,AAA', 'data:image/png;base64,BBB']
    const { result, opts } = setup({ pendingImages: images })
    await send(result, 'milk')
    typeOut(FAILED_LINE)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(opts.pendingImages).toEqual([]) // the failed send took them

    run(() => result.current.homePennyBtns[0].onClick())
    expect(result.current.chatText).toBe('milk')
    expect(opts.pendingImages).toEqual(images)
    expect(opts.setPendingImages).toHaveBeenLastCalledWith(images)
    expect(fetchMock).toHaveBeenCalledTimes(1) // not sent until its short delay

    await act(async () => { vi.advanceTimersByTime(100) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    const [url, init] = fetchMock.mock.calls[1]
    expect(url).toBe('/api/list/parse')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ text: 'milk', images })

    // And nothing else follows by itself.
    await act(async () => { vi.advanceTimersByTime(60_000) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('sends nothing at all until the user asks: a failure never retries by itself', async () => {
    fetchMock.mockResolvedValue(jsonRes(500, { error: 'boom' }))
    const { result } = setup()
    await send(result, 'milk')
    await act(async () => { vi.advanceTimersByTime(120_000) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('one send makes exactly one parse request', async () => {
    fetchMock.mockResolvedValue(jsonRes(500, { error: 'boom' }))
    const { result } = setup()
    await send(result, 'milk')
    expect(fetchMock.mock.calls.filter(c => c[0] === '/api/list/parse')).toHaveLength(1)
  })
})

describe('guards: lines that must not change', () => {
  it('a 429 still says "Hold on — give it a minute and try again." with Try again', async () => {
    fetchMock.mockResolvedValue(jsonRes(429, { error: 'Too many requests — please wait a few minutes' }))
    const { result } = setup()
    await send(result, 'milk')
    typeOut(RATE_LIMIT_LINE)
    expect(result.current.homePennyText).toBe(RATE_LIMIT_LINE)
    expect(result.current.homePennyBtns.map(b => b.label)).toEqual(['Try again'])
  })

  it('a network failure still says "Couldn\'t connect — check your connection and try again."', async () => {
    fetchMock.mockRejectedValue(new TypeError('Failed to fetch'))
    const { result } = setup()
    await send(result, 'milk')
    typeOut(OFFLINE_LINE)
    expect(result.current.homePennyText).toBe(OFFLINE_LINE)
    expect(result.current.homePennyBtns.map(b => b.label)).toEqual(['Try again'])
  })

  it('a 401 still goes to the session handler and Penny says nothing', async () => {
    fetchMock.mockResolvedValue(jsonRes(401, {}))
    const { result, opts } = setup()
    await send(result, 'milk')
    expect(opts.handleSessionExpired).toHaveBeenCalledTimes(1)
    expect(result.current.homePennyText).toBe('')
  })
})

// W8 (BACKLOG follow-up, L31): Try again puts the text back and sends after
// 100 ms. Without a guard, a double tap sent the same command twice, and the
// 8-second "taking longer" nudge could resend a command that was still running.
describe('Try again sends once', () => {
  const pending = () => new Promise<Response>(() => {})

  it('a double tap on Try again sends one more request, not two', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes(500, { error: 'boom' }))
      .mockReturnValue(pending())
    const { result } = setup()
    await send(result, 'milk')
    typeOut(FAILED_LINE)
    const btn = result.current.homePennyBtns[0]
    run(() => { btn.onClick(); btn.onClick() })
    await act(async () => { vi.advanceTimersByTime(100) })
    await act(async () => { vi.advanceTimersByTime(1_000) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('a second tap after the retry has started sends nothing and leaves the box empty', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes(500, { error: 'boom' }))
      .mockReturnValue(pending())
    const { result } = setup()
    await send(result, 'milk')
    typeOut(FAILED_LINE)
    const btn = result.current.homePennyBtns[0]
    run(() => btn.onClick())
    await act(async () => { vi.advanceTimersByTime(100) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(result.current.chatText).toBe('')
    run(() => btn.onClick())
    await act(async () => { vi.advanceTimersByTime(1_000) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(result.current.chatText).toBe('')
  })

  it('the 8-second nudge\'s Try again does not resend a command still running', async () => {
    fetchMock.mockReturnValue(pending())
    const { result } = setup()
    act(() => result.current.setChatText('milk'))
    await act(async () => { void result.current.handleSendChat() })
    await act(async () => { vi.advanceTimersByTime(8_000) })
    settle()
    expect(result.current.homePennyBtns.map(b => b.label)).toEqual(['Try again'])
    run(() => result.current.homePennyBtns[0].onClick())
    await act(async () => { vi.advanceTimersByTime(1_000) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(result.current.chatText).toBe('')
  })

  it('the 8-second nudge\'s Try again, tapped after the command finished, sends nothing', async () => {
    let resolve: (r: Response) => void = () => {}
    fetchMock.mockReturnValueOnce(new Promise<Response>(r => { resolve = r })).mockReturnValue(pending())
    const { result } = setup()
    act(() => result.current.setChatText('milk'))
    let p: Promise<void> = Promise.resolve()
    await act(async () => { p = result.current.handleSendChat() })
    await act(async () => { vi.advanceTimersByTime(8_000) })
    settle()
    const nudge = result.current.homePennyBtns[0]
    expect(nudge.label).toBe('Try again')
    await act(async () => { resolve(jsonRes(200, { action: 'search' })); await p })
    run(() => nudge.onClick())
    await act(async () => { vi.advanceTimersByTime(1_000) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(result.current.chatText).toBe('')
  })

  it('two sends in the same moment make one request', async () => {
    fetchMock.mockReturnValue(pending())
    const { result } = setup()
    act(() => result.current.setChatText('milk'))
    await act(async () => { void result.current.handleSendChat(); void result.current.handleSendChat() })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('after a failure the box takes a new send', async () => {
    fetchMock.mockResolvedValue(jsonRes(500, { error: 'boom' }))
    const { result } = setup()
    await send(result, 'milk')
    await send(result, 'eggs')
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('after an async (202) result arrives the box takes a new send', async () => {
    fetchMock.mockResolvedValue(jsonRes(202, { message: 'Working on it...' }))
    const { result } = setup()
    await send(result, 'milk')
    run(() => result.current.processParseResult({ action: 'add', items: [] }))
    await send(result, 'eggs')
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('after an async (202) result never arrives the box takes a new send once released', async () => {
    fetchMock.mockResolvedValue(jsonRes(202, { message: 'Working on it...' }))
    const { result } = setup()
    await send(result, 'milk')
    await send(result, 'eggs')
    expect(fetchMock).toHaveBeenCalledTimes(1) // still running
    await act(async () => { vi.advanceTimersByTime(60_000) })
    await send(result, 'eggs')
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})

// W8 (BACKLOG follow-up, L28): text over 8,000 characters gets a 400 with
// this exact error (handlers_list.go parseTextTooLongMessage). Penny types that
// sentence (panel-approved, L28) and offers no resend: the same text would fail
// again. Every other failure keeps L31's line.
describe('a message that is too long', () => {
  const TOO_LONG = 'That message is too long. Send it in smaller parts.'

  it('a 400 with the too-long error: Penny types that sentence and offers no button', async () => {
    const { result, line } = await failedLine(jsonRes(400, { error: TOO_LONG }), 'x'.repeat(8_001))
    expect(line).toBe(TOO_LONG)
    expect(result.current.homePennyBtns).toEqual([])
  })

  it('nothing is resent afterwards', async () => {
    await failedLine(jsonRes(400, { error: TOO_LONG }), 'x'.repeat(8_001))
    await act(async () => { vi.advanceTimersByTime(120_000) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['another status with the same words', () => jsonRes(413, { error: TOO_LONG })],
    ['a 400 with other words', () => jsonRes(400, { error: 'Invalid request body' })],
    ['a 400 whose words only start the same', () => jsonRes(400, { error: TOO_LONG + ' Detail.' })],
    ['a 400 with no body', () => noBody(400)],
  ])('%s keeps the fixed line and Try again', async (_name, mk) => {
    const { result, line } = await failedLine(mk())
    expect(line).toBe(FAILED_LINE)
    expect(result.current.homePennyBtns.map(b => b.label)).toEqual(['Try again'])
  })
})
