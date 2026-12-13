/**
 * A/B Testing Client
 *
 * The server assigns each test's variant by household (ab_testing.go) and reads
 * it where it acts (Penny's onboarding_v2 check), so the app keeps no copy of a
 * variant that could go stale when someone joins or leaves a household. The app
 * only reports events:
 *
 *   trackEvent('swap_cta_copy', 'swap_accepted', 1);
 */

const API_BASE = '';

/**
 * Track a metric event for an A/B test.
 * Fire-and-forget — does not block UI.
 */
export function trackEvent(testName: string, event: string, value: number = 1): void {
  fetch(`${API_BASE}/api/ab/event`, {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ test: testName, event, value }),
  }).catch(() => {}); // Silently fail — analytics should never break the app
}
