import type { CollectionRead } from '../../api/types'

const opSign: Record<string, string> = { eq: '=', ne: '≠', gt: '>', gte: '≥', lt: '<', lte: '≤', in: 'in' }

/**
 * docsText says what a query on the drop's own documents reads, in one line: the collection, its
 * conditions, then the fields it returns or how it groups, counts and aggregates, then its order.
 * A value is shown as JSON, so text keeps its quotes; a parameter is shown as {{name}}.
 */
export function docsText(d: CollectionRead): string {
  const shown = (v: unknown) => (typeof v === 'string' && /^\{\{\w+\}\}$/.test(v) ? v : JSON.stringify(v))
  const conds = (d.where ?? []).map((c) => `${c.field} ${opSign[c.op] ?? c.op} ${shown(c.value)}`)
  const parts = [d.collection + (conds.length ? ` where ${conds.join(' and ')}` : '')]
  if (d.groupBy) parts.push(`grouped by ${d.groupBy}`)
  if (d.count) parts.push('count')
  // A distinct count reads as what it counts, not as its key.
  for (const a of d.aggs ?? []) parts.push(a.fn === 'count_distinct' ? `distinct ${a.field}` : `${a.fn} of ${a.field}`)
  if (d.fields?.length) parts.push(`fields ${d.fields.join(', ')}`)
  if (d.orderBy) parts.push(`ordered by ${d.orderBy}${d.desc ? ' descending' : ''}`)
  return parts.join(', ')
}

/** docsSourceName is what the built-in source is called wherever a person reads it. */
export const docsSourceName = 'This drop’s documents'

/**
 * queryBlock cuts one query's own block out of a version's _dropshelf/queries.yaml: the line that
 * names it under queries, and every line after it that is blank or indented deeper, with
 * the block's indent taken off. Trailing blank lines are dropped. It is undefined when the file has
 * no such query, which a hand-written file a parser would read differently can also cause.
 */
export function queryBlock(yaml: string, name: string): string | undefined {
  const lines = yaml.replace(/\r\n?/g, '\n').split('\n')
  const top = lines.findIndex((l) => /^queries\s*:\s*(#.*)?$/.test(l))
  if (top < 0) return undefined
  const key = new RegExp(`^(\\s+)(["']?)${escape(name)}\\2\\s*:(\\s|$)`)
  // The queries' names sit at the indent of the first line under queries that is not blank or a comment.
  let indent = -1
  for (let i = top + 1; i < lines.length; i++) {
    const l = lines[i]
    if (l.trim() === '' || l.trim().startsWith('#')) continue
    // The queries map ends at the next line that starts at the left edge.
    if (/^\S/.test(l)) return undefined
    const at = l.length - l.trimStart().length
    if (indent < 0) indent = at
    if (at !== indent || !key.test(l)) continue
    const out = [l.slice(indent)]
    for (let j = i + 1; j < lines.length; j++) {
      const n = lines[j]
      // A comment at the key's own indent or less belongs to what follows, as the next key does.
      if (n.trim() !== '' && n.length - n.trimStart().length <= indent) break
      out.push(n.slice(Math.min(indent, n.length - n.trimStart().length)))
    }
    while (out.length > 1 && out[out.length - 1].trim() === '') out.pop()
    return out.join('\n')
  }
  return undefined
}

function escape(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}
