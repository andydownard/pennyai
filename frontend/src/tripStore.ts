// The trip the next receipt proves. The server saves a trip before a list is
// cleared (and when the shopper says they are done) and returns its id; the
// receipt upload sends it back. This is a per-device convenience only: without
// it the server uses the household's current trip.

const KEY = 'groflo_trip_id'

export function rememberTrip(data: unknown): void {
  const id = (data as { trip_id?: unknown } | null | undefined)?.trip_id
  if (typeof id !== 'number' || !Number.isInteger(id) || id <= 0) return
  try { localStorage.setItem(KEY, String(id)) } catch { /* storage unavailable */ }
}

// Called once a receipt for the trip has been read, so a later receipt is not
// sent against an old trip.
export function forgetTrip(): void {
  try { localStorage.removeItem(KEY) } catch { /* storage unavailable */ }
}

export function currentTrip(): number | undefined {
  try {
    const id = Number(localStorage.getItem(KEY))
    return Number.isInteger(id) && id > 0 ? id : undefined
  } catch {
    return undefined
  }
}
