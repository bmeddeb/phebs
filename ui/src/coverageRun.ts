import type { CoverageRun } from './api'

// runServed reports current publication authority: a legacy published run
// or a domain served from its fenced partitioned root (PHEBS-37). It lives
// outside ./api so page tests that mock the network module keep it real.
export function runServed(run: CoverageRun): boolean {
  return run.status === 'published' || run.status === 'partitioned'
}

// measuredCount renders a coverage count, or 'not measured' when the run's
// posture says the zero is a placeholder (a partitioned root, PHEBS-58).
export function measuredCount(count: number, posture?: string): number | string {
  return posture === 'not_measured' ? 'not measured' : count
}
