package postgres

import (
	"fmt"
	"strconv"
)

type PostgresDialect struct{}

func (PostgresDialect) Param(index int) string {
	return "$" + strconv.Itoa(index)
}

func (PostgresDialect) Like(field string, param string) string {
	return field + " ILIKE " + param
}

func (PostgresDialect) NotLike(field string, param string) string {
	return field + " NOT ILIKE " + param
}

// ArrayMembership binds IN lists as one array: the SQL text is the same for
// any list length. <> ALL keeps NOT IN's NULL semantics.
func (PostgresDialect) ArrayMembership(field, param string, negate bool) string {
	if negate {
		return field + " <> ALL(" + param + ")"
	}
	return field + " = ANY(" + param + ")"
}

// ArrayOverlap is the && operator: it is served by a GIN index on the column.
func (PostgresDialect) ArrayOverlap(field, param string) string {
	return field + " && " + param
}

func (PostgresDialect) BuildPagination(query string, order string, limit uint16, offset uint64) string {
	if order == "" {
		return fmt.Sprintf("%s LIMIT %d OFFSET %d", query, limit, offset)
	}
	return fmt.Sprintf("%s ORDER BY %s LIMIT %d OFFSET %d", query, order, limit, offset)
}

// BuildKeyPagination reads the page's keys into one array (the CTE is read
// twice, so it is computed once) and filters query by it with = ANY: a
// restriction on the key column reaches the index of the key's table however
// many joins query has, where a join against the keys would be planned after
// them once query passes join_collapse_limit. The array goes through
// ARRAY(SELECT unnest(...)) because = ANY (subquery) compares the key with
// each row of the subquery, and that row is the whole array.
func (d PostgresDialect) BuildKeyPagination(query, keyQuery, keyColumn, order string, limit uint16, offset uint64) string {
	return fmt.Sprintf("WITH sqln_page AS (SELECT ARRAY(%s) AS keys)\n"+
		"SELECT sqln_rows.* FROM (%s) sqln_rows\n"+
		"WHERE sqln_rows.%s = ANY(ARRAY(SELECT unnest(keys) FROM sqln_page))\n"+
		"ORDER BY array_position((SELECT keys FROM sqln_page), sqln_rows.%s)",
		d.BuildPagination(keyQuery, order, limit, offset), query, keyColumn, keyColumn)
}

// COUNT(*) rather than COUNT(tb.*): both count the same rows (an all-NULL row
// included), but naming the composite row forces the planner to materialize it,
// and it then gives up eliminating the unique-key LEFT JOINs nothing projects.
func (PostgresDialect) BuildCount(query string) string {
	return fmt.Sprintf("SELECT COUNT(*) FROM (%s) tb", query)
}
