// posthog-js is loaded lazily so it stays out of the initial render bundle.
// It is initialized in main.tsx (on idle); the same module singleton is shared
// here, so __loaded reflects that init. track()/identify() no-op until then.
let posthogPromise: Promise<typeof import('posthog-js').default> | null = null
function loadPosthog() {
  if (!posthogPromise) posthogPromise = import('posthog-js').then(m => m.default)
  return posthogPromise
}

// The only event fields PostHog ever receives (the privacy policy lists them). Money
// amounts, brands and deal IDs are dropped here, whatever a caller passes.
const ALLOWED_PROPS = new Set([
  'count', 'items', 'method', 'outcome', 'source', 'in_household', 'status',
  'signed_in', 'month', 'prompt_count', 'learnings_count',
])

export function analyticsProps(properties: Record<string, unknown>): Record<string, unknown> {
  return Object.fromEntries(Object.entries(properties).filter(([k]) => ALLOWED_PROPS.has(k)))
}

export function track(event: string, properties?: Record<string, unknown>) {
  const props = properties && analyticsProps(properties)
  loadPosthog().then(posthog => {
    if (posthog.__loaded) posthog.capture(event, props)
  }).catch(() => { /* analytics should never break the app */ })
}

export function identify(userId: string) {
  loadPosthog().then(posthog => {
    if (posthog.__loaded) posthog.identify(String(userId))
  }).catch(() => { /* analytics should never break the app */ })
}

/** At sign-out: the next person on this device starts as a new, anonymous visitor. */
export function resetAnalytics() {
  loadPosthog().then(posthog => {
    if (posthog.__loaded) posthog.reset()
  }).catch(() => { /* analytics should never break the app */ })
}
