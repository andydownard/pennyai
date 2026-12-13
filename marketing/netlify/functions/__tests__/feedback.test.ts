import { readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, it, expect, beforeEach, vi } from 'vitest'

// The feedback function is retired (owner decision 2026-10-07: Groflo uses no
// phone numbers; admin feedback lives in the app, keyed on the Clerk id). It
// answers 410 to everything except the CORS preflight, reads nothing and writes
// nothing. Every Supabase client the function might build is counted here, and
// the count must stay at zero.
const supabase = vi.hoisted(() => ({ createClient: vi.fn() }))
vi.mock('@supabase/supabase-js', async () => {
  const mock = await import('./_supabase-mock')
  supabase.createClient.mockImplementation(mock.createClient)
  return { createClient: supabase.createClient }
})

import { __mockState, resetMockState } from './_supabase-mock'
import feedback from '../feedback.mts'

// The two numbers the function used to accept. They open nothing now.
const OLD_NUMBERS = ['3104861833', '6264043580']
const OLD_NUMBER_FORMS = ['3104861833', '+13104861833', '(310) 486-1833', '6264043580', '+16264043580', '(626) 404-3580']
const ENDPOINT = 'https://groflo.io/.netlify/functions/feedback'

function postBody(body: unknown): Request {
  return new Request(ENDPOINT, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: typeof body === 'string' ? body : JSON.stringify(body),
  })
}

function getReq(qs: string): Request {
  return new Request(`${ENDPOINT}${qs}`, { method: 'GET' })
}

const ctx = {} as Parameters<typeof feedback>[1]

function expectNothingTouchedSupabase() {
  expect(supabase.createClient).not.toHaveBeenCalled()
  expect(__mockState.insertCalls.length).toBe(0)
  expect(__mockState.tables.feedback_requests.rows.length).toBe(0)
}

function expectGone(res: Response) {
  expect(res.status).toBe(410)
  expect(res.headers.get('Content-Type')).toBe('application/json')
  expect(res.headers.get('Access-Control-Allow-Origin')).toBe('*')
  expect(res.headers.get('Access-Control-Allow-Headers')).toBe('Content-Type')
}

describe('feedback Netlify function (retired)', () => {
  beforeEach(() => {
    resetMockState()
    supabase.createClient.mockClear()
    process.env.SUPABASE_URL = 'https://test.supabase.co'
    process.env.SUPABASE_SERVICE_ROLE_KEY = 'service-role-test-key'
  })

  describe('CORS preflight (unchanged)', () => {
    it('responds 204 to OPTIONS with the CORS headers', async () => {
      const res = await feedback(new Request(ENDPOINT, { method: 'OPTIONS' }), ctx)
      expect(res.status).toBe(204)
      expect(res.headers.get('Access-Control-Allow-Origin')).toBe('*')
      expect(res.headers.get('Access-Control-Allow-Methods')).toContain('POST')
      expect(res.headers.get('Access-Control-Allow-Headers')).toBe('Content-Type')
      expect(await res.text()).toBe('')
    })

    it('touches nothing on a preflight', async () => {
      await feedback(new Request(ENDPOINT, { method: 'OPTIONS' }), ctx)
      expectNothingTouchedSupabase()
    })
  })

  describe('every other method answers 410 {"error":"gone"}', () => {
    it.each(['GET', 'POST', 'PUT', 'DELETE', 'PATCH'])('%s answers 410 with JSON, CORS headers and the gone body', async (method) => {
      const res = await feedback(new Request(ENDPOINT, { method }), ctx)
      expectGone(res)
      expect(await res.json()).toEqual({ error: 'gone' })
      expectNothingTouchedSupabase()
    })

    it.each(['PUT', 'DELETE'])('%s answers 410, not the old 405', async (method) => {
      const res = await feedback(new Request(ENDPOINT, { method }), ctx)
      expect(res.status).not.toBe(405)
      expect(res.status).toBe(410)
    })
  })

  describe('GET: no triage notes leave', () => {
    it.each(OLD_NUMBERS)('GET ?phone=%s answers 410 and reads nothing', async (phone) => {
      const res = await feedback(getReq(`?phone=${phone}`), ctx)
      expectGone(res)
      expect(await res.json()).toEqual({ error: 'gone' })
      expectNothingTouchedSupabase()
    })

    it('does not return stored feedback or admin notes to the holder of an old number', async () => {
      __mockState.tables.feedback_requests.rows.push({
        id: 1,
        phone: OLD_NUMBERS[0],
        body: 'Please fix the list',
        urgency: 'normal',
        status: 'reviewed',
        admin_notes: 'Triage note: next sprint',
        created_at: new Date().toISOString(),
      })
      const res = await feedback(getReq(`?phone=${OLD_NUMBERS[0]}`), ctx)
      const text = await res.text()
      expect(res.status).toBe(410)
      expect(text).not.toContain('Triage note')
      expect(text).not.toContain('Please fix the list')
      expect(supabase.createClient).not.toHaveBeenCalled()
    })

    it.each(OLD_NUMBER_FORMS)('GET ?phone=%s in any form answers 410', async (phone) => {
      const res = await feedback(getReq(`?phone=${encodeURIComponent(phone)}`), ctx)
      expect(res.status).toBe(410)
      expectNothingTouchedSupabase()
    })
  })

  describe('POST: nothing is written', () => {
    it.each(OLD_NUMBER_FORMS)('POST with the old number %s and a valid body answers 410 and inserts nothing', async (phone) => {
      const res = await feedback(postBody({ phone, body: 'hello', urgency: 'critical' }), ctx)
      expectGone(res)
      expect(await res.json()).toEqual({ error: 'gone' })
      expectNothingTouchedSupabase()
    })

    it('POST twice answers 410 twice and inserts nothing (idempotent)', async () => {
      const first = await feedback(postBody({ phone: OLD_NUMBERS[0], body: 'same message' }), ctx)
      const second = await feedback(postBody({ phone: OLD_NUMBERS[0], body: 'same message' }), ctx)
      expect(first.status).toBe(410)
      expect(second.status).toBe(410)
      expect(await first.json()).toEqual(await second.json())
      expectNothingTouchedSupabase()
    })

    it('POST ten times in a row never creates a row, so there is nothing to rate-limit', async () => {
      for (let i = 0; i < 10; i++) {
        const res = await feedback(postBody({ phone: OLD_NUMBERS[1], body: `msg ${i}` }), ctx)
        expect(res.status).toBe(410)
      }
      expectNothingTouchedSupabase()
    })

    it.each([
      ['an unknown number', { phone: '5550001234', body: 'hi' }],
      ['no phone', { body: 'hi' }],
      ['an empty body', { phone: OLD_NUMBERS[0], body: '' }],
      ['an oversized body', { phone: OLD_NUMBERS[0], body: 'a'.repeat(10_001) }],
    ])('POST with %s answers 410 (never 400, 403 or 429)', async (_label, payload) => {
      const res = await feedback(postBody(payload), ctx)
      expect(res.status).toBe(410)
      expectNothingTouchedSupabase()
    })

    it('POST with malformed JSON answers 410, not 500', async () => {
      const res = await feedback(postBody('not json'), ctx)
      expect(res.status).toBe(410)
      expect(await res.json()).toEqual({ error: 'gone' })
      expectNothingTouchedSupabase()
    })
  })

  describe('no Supabase', () => {
    it('answers 410 when SUPABASE_URL and SUPABASE_SERVICE_ROLE_KEY are unset (no 500)', async () => {
      delete process.env.SUPABASE_URL
      delete process.env.SUPABASE_SERVICE_ROLE_KEY
      for (const req of [postBody({ phone: OLD_NUMBERS[0], body: 'hi' }), getReq(`?phone=${OLD_NUMBERS[0]}`)]) {
        const res = await feedback(req, ctx)
        expect(res.status).toBe(410)
      }
      expectNothingTouchedSupabase()
    })

    it('does not log an error while retiring', async () => {
      const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
      await feedback(postBody('not json'), ctx)
      await feedback(getReq(''), ctx)
      expect(errSpy).not.toHaveBeenCalled()
      errSpy.mockRestore()
    })
  })

  describe('source', () => {
    const source = readFileSync(path.resolve(__dirname, '..', 'feedback.mts'), 'utf8')

    it('imports no Supabase client', () => {
      expect(source).not.toContain('@supabase/supabase-js')
      expect(source).not.toMatch(/createClient|\.from\(/)
    })

    it('holds no phone normalizer and no phone number (the allowlist scan is in __tests__/no-phone-credentials.test.ts)', () => {
      expect(source).not.toMatch(/normalizePhone/)
      expect(source).not.toMatch(/\d{10}/)
    })
  })
})
