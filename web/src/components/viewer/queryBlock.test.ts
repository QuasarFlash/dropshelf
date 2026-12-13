import { expect, test } from 'vitest'
import { queryBlock } from './queryBlock'

const file = `# the drop's queries
queries:
  signups_by_day:                     # demos/sites/signups
    source: demo-warehouse
    sql: |
      SELECT day, sum(signups) AS signups

      FROM marketing.daily_signups
    params:
      from: { type: date, default: "2026-09-01" }

  # the tracker
  "issues":
    source: demo-tracker
    tool: list_issues
other: true
`

test('cuts a query’s own block, blank lines inside it kept, its indent taken off', () => {
  expect(queryBlock(file, 'signups_by_day')).toBe(`signups_by_day:                     # demos/sites/signups
  source: demo-warehouse
  sql: |
    SELECT day, sum(signups) AS signups

    FROM marketing.daily_signups
  params:
    from: { type: date, default: "2026-09-01" }`)
  expect(queryBlock(file, 'issues')).toBe('"issues":\n  source: demo-tracker\n  tool: list_issues')
})

test('is undefined for a name the queries do not have, or a file without queries', () => {
  expect(queryBlock(file, 'source')).toBeUndefined()
  expect(queryBlock(file, 'other')).toBeUndefined()
  expect(queryBlock('other: 1\n', 'issues')).toBeUndefined()
  expect(queryBlock(file, 'signups.by.day')).toBeUndefined()
})
