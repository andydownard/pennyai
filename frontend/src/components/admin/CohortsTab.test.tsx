import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { CohortsTab, cohortWeekLabel } from './CohortsTab'

describe('cohortWeekLabel', () => {
  it('shows an ISO week label as it is', () => {
    expect(cohortWeekLabel('2026-W49')).toBe('2026-W49')
    expect(cohortWeekLabel('2027-W01')).toBe('2027-W01')
  })

  it('never renders NaN', () => {
    for (const label of ['2026-W49', '2026-W01', 'garbage', '']) {
      expect(cohortWeekLabel(label)).not.toMatch(/NaN/)
    }
  })
})

describe('CohortsTab', () => {
  it('renders each ISO cohort week without NaN', () => {
    render(<CohortsTab loading={false} data={{ cohorts: [
      { cohort_week: '2026-W49', user_count: 4, retained_count: 2, avg_swaps: 1.5 },
      { cohort_week: '2025-W52', user_count: 1, retained_count: 0, avg_swaps: 0 },
    ] }} />)
    expect(screen.getByText('2026-W49')).toBeTruthy()
    expect(screen.getByText('2025-W52')).toBeTruthy()
    expect(document.body.textContent).not.toMatch(/NaN/)
  })
})
