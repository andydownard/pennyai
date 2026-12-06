import type { Context } from '@netlify/functions'

// Retired. Groflo uses no phone numbers (owner decision 2026-10-07), and admin
// feedback lives in the app, keyed on the Clerk id. The path stays so an old
// client gets a plain answer: everything but the CORS preflight is 410 Gone.
// Nothing is read and nothing is written.

function corsHeaders() {
  return {
    'Access-Control-Allow-Origin': '*',
    'Access-Control-Allow-Headers': 'Content-Type',
    'Access-Control-Allow-Methods': 'GET, POST, OPTIONS',
  }
}

export default async (req: Request, _context: Context) => {
  // CORS preflight
  if (req.method === 'OPTIONS') {
    return new Response(null, { status: 204, headers: corsHeaders() })
  }

  return new Response(JSON.stringify({ error: 'gone' }), {
    status: 410,
    headers: { ...corsHeaders(), 'Content-Type': 'application/json' },
  })
}
