import { useEffect, useRef } from 'react'
import { fetchAPI } from '../api'
import { track } from '../analytics'

/**
 * Savings milestones speak through Penny's line, not a modal (one
 * interruption at a time on Home, owner decision 2026-12-12). Checked once
 * per session when Home is active; a milestone said is acknowledged on the
 * server so it is said once.
 */
export function useMilestoneLine(active: boolean, say: (line: string) => void) {
  const checkedRef = useRef(false)
  const sayRef = useRef(say)
  sayRef.current = say

  useEffect(() => {
    if (!active || checkedRef.current) return
    checkedRef.current = true
    fetchAPI('/api/milestones/check').then(d => {
      const m = (d && !Array.isArray(d) ? (d as { milestone?: { cents: number; dollars: string } | null }).milestone : null)
      if (!m || !m.dollars) return
      sayRef.current(`You've passed ${m.dollars} in rebates with Groflo. Nice work.`)
      track('milestone_reached', { cents: m.cents })
      fetchAPI('/api/milestones/ack', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ cents: m.cents }),
      }).catch(() => {})
    }).catch(() => {})
  }, [active])
}
