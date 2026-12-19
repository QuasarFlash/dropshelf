import { expect, test } from 'vitest'
import { docsText, queryBlock } from './queryBlock'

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

test('docsText says what a query on the drop’s documents reads, in one line', () => {
  expect(docsText({ collection: 'orders', groupBy: 'place', count: true, aggs: [{ fn: 'sum', field: 'amount' }, { fn: 'count_distinct', field: 'customer' }] })).toBe(
    'orders, grouped by place, count, sum of amount, distinct customer',
  )
  expect(docsText({ collection: 'goals', where: [{ field: 'year', op: 'eq', value: '{{year}}' }], groupBy: 'track', count: true })).toBe('goals where year = {{year}}, grouped by track, count')
  expect(
    docsText({
      collection: 'orders',
      where: [
        { field: 'amount', op: 'gte', value: 10 },
        { field: 'status', op: 'in', value: ['open', 'late'] },
        { field: 'place', op: 'ne', value: 'Pho' },
      ],
      groupBy: 'place',
      count: true,
      aggs: [
        { fn: 'sum', field: 'amount' },
        { fn: 'avg', field: 'amount' },
      ],
      orderBy: 'sum_amount',
      desc: true,
    }),
  ).toBe('orders where amount ≥ 10 and status in ["open","late"] and place ≠ "Pho", grouped by place, count, sum of amount, avg of amount, ordered by sum_amount descending')
  expect(docsText({ collection: 'goals', fields: ['track', 'goal'], orderBy: 'track' })).toBe('goals, fields track, goal, ordered by track')
  expect(docsText({ collection: 'votes', count: true })).toBe('votes, count')
})
