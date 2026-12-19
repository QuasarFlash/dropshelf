package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dropshelf/dropshelf/internal/store"
)

// aggFns are the aggregates a grouped read takes, by name.
var aggFns = map[string]bool{"sum": true, "min": true, "max": true, "avg": true}

// distinctFn counts the different values of a field, whatever their type. Of the columns it reads
// who created and who last changed a document, and no other.
const distinctFn = "count_distinct"

// maxAggregateGroups is the most groups one read returns when its caller sets no limit.
const maxAggregateGroups = 1000

// Aggregate is one statement. The filter and the group's value are read first; the outer part
// groups them, so the order can name the group's value without repeating its expression. An
// aggregate reads a field only where it is a number, which the CASE guards: a cast of text would
// fail the whole statement. A distinct count reads any value.
func (r *docs) Aggregate(ctx context.Context, dropID, collection string, q store.DocAggregate) ([]store.DocGroup, int64, error) {
	args := []any{dropID, collection}
	conds := []string{"drop_id = $1", "collection = $2"}
	for _, c := range q.Where {
		cond, err := condition(c, &args)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: %v", store.ErrInvalidCursor, err)
		}
		conds = append(conds, cond)
	}
	group := "'null'::jsonb"
	if q.GroupBy != "" {
		args = append(args, q.GroupBy)
		group = dataField(len(args))
	}
	cols := []string{"g::text", "count(*)"}
	var notNumber []string
	aggExpr := map[string]string{}
	for _, a := range q.Aggs {
		if a.Fn == distinctFn {
			// Any value counts, so nothing is skipped. JSON null is no value, as a missing field is not.
			value := columnOf[a.Field]
			switch {
			case a.Field == "createdBy" || a.Field == "updatedBy":
			case value != "":
				return nil, 0, fmt.Errorf("postgres: a distinct count reads a field, createdBy or updatedBy, not %s", a.Field)
			default:
				args = append(args, a.Field)
				value = fmt.Sprintf("NULLIF(data->$%d, 'null'::jsonb)", len(args))
			}
			expr := "count(DISTINCT " + value + ")"
			aggExpr[a.Fn+":"+a.Field] = expr
			cols = append(cols, expr+"::text")
			continue
		}
		if !aggFns[a.Fn] {
			return nil, 0, fmt.Errorf("postgres: aggregate %q is not sum, min, max, avg or count_distinct", a.Fn)
		}
		args = append(args, a.Field)
		n := len(args)
		expr := fmt.Sprintf("%s(CASE WHEN jsonb_typeof(data->$%d) = 'number' THEN (data->$%d #>> '{}')::numeric END)", a.Fn, n, n)
		aggExpr[a.Fn+":"+a.Field] = expr
		cols = append(cols, "trim_scale("+expr+")::text")
		notNumber = append(notNumber, fmt.Sprintf("jsonb_typeof(data->$%d) NOT IN ('number', 'null')", n))
	}
	skipped := "0"
	if len(notNumber) > 0 {
		skipped = "count(*) FILTER (WHERE " + strings.Join(notNumber, " OR ") + ")"
	}
	dir := "ASC"
	if q.Desc {
		dir = "DESC"
	}
	byValue := fieldKey("g")
	var order string
	// The group's own name comes first: a field named count is ordered as the group it is.
	switch q.OrderBy {
	case "", q.GroupBy:
		order = byValue + " " + dir
	case "count":
		order = "count(*) " + dir + ", " + byValue
	default:
		expr, ok := aggExpr[q.OrderBy]
		if !ok {
			return nil, 0, fmt.Errorf("postgres: an aggregate is ordered by its group, count or one of its aggregates, not %q", q.OrderBy)
		}
		order = expr + " " + dir + " NULLS LAST, " + byValue
	}
	limit := q.Limit
	if limit <= 0 {
		limit = maxAggregateGroups
	}
	inner := "SELECT " + group + " AS g, data, created_by, updated_by FROM docs WHERE " + strings.Join(conds, " AND ")
	var stmt string
	if q.GroupBy == "" {
		// No GROUP BY: one row, of nothing too.
		cols[0] = "'null'"
		stmt = "SELECT " + strings.Join(cols, ", ") + ", " + skipped + " FROM (" + inner + ") t"
	} else {
		args = append(args, limit)
		stmt = "SELECT " + strings.Join(cols, ", ") + ", sum(" + skipped + ") OVER () FROM (" + inner + ") t GROUP BY g ORDER BY " + order +
			fmt.Sprintf(" LIMIT $%d", len(args))
	}
	rows, err := r.db.q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.DocGroup
	var skippedDocs, size int64
	for rows.Next() {
		var g store.DocGroup
		var key string
		values := make([]sql.NullString, len(q.Aggs))
		dest := []any{&key, &g.Count}
		for i := range values {
			dest = append(dest, &values[i])
		}
		dest = append(dest, &skippedDocs)
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, err
		}
		g.Group = json.RawMessage(key)
		size += int64(len(key))
		for _, v := range values {
			if v.Valid {
				g.Values = append(g.Values, json.RawMessage(v.String))
				size += int64(len(v.String))
			} else {
				g.Values = append(g.Values, json.RawMessage("null"))
			}
		}
		if q.MaxBytes > 0 && size > q.MaxBytes {
			return nil, 0, store.ErrAggregateTooLarge
		}
		out = append(out, g)
	}
	return out, skippedDocs, rows.Err()
}
