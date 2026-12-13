/**
 * Offer freshness. Turning sponsored deals off bumps the epoch; any request
 * that started before it (a list reload, a chat add, an async parse result)
 * may not put offers back on screen when it lands. Requests started after it
 * show what the server sends (the server owns the opt-out).
 */
let epoch = 0

export const swapGate = {
  /** Take at the start of a request that may bring offers. */
  stamp: (): number => epoch,
  /** True if no opt-out happened since the stamp was taken. */
  isCurrent: (stamp: number): boolean => stamp === epoch,
  /** Call when sponsored deals are turned off. */
  bump: (): void => { epoch++ },
}
