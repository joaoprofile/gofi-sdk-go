package criteria

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
)

// Full-text search

// Match produces the full-text condition of s on its index:
//   - PostgreSQL → p.<vector> @@ to_tsquery('<config>'::regconfig, $n)
//   - MySQL      → MATCH(p.col1, p.col2) AGAINST (? IN BOOLEAN MODE)
//
// The indexed columns are qualified by the alias of the index's table in the
// query (see fts.Search.On). The search string is bound as a parameter. Build
// fails with ErrInvalidValue wrapping fts.ErrEmptySearch when no searchable
// word remains, and fts.ErrUnsupported on dialects without full-text search.
// Queries run through the sqln manager check the index exists first.
func Match(s fts.Search) Predicate {
	return Predicate{operator: driver.Search, search: &s}
}

// MatchOrEqual is Match(s), also true where any of columns equals one of
// values, so a code the full-text parser splits (e.g. "AB-12/3") is still
// found, through the columns' own indexes. values bind once, as an array,
// where the dialect allows (c1 = ANY($n) OR c2 = ANY($n)), else as an IN
// list per column. When s leaves no searchable word, only the equality
// remains. columns must be column references; without values it is Match(s).
func MatchOrEqual(s fts.Search, columns []string, values []string) Predicate {
	p := Match(s)
	if len(values) > 0 {
		p.exact, p.value = columns, values
	}
	return p
}

// ByRelevance orders by the relevance of s on its index, most relevant first.
func ByRelevance(s fts.Search) Order {
	return Order{Direction: DESC, search: &s}
}

// SelectRelevance adds the relevance of s to the SELECT list as alias, so a
// paged query can sort by it (pagination.NewSort(alias, pagination.DESC)).
// alias must be a column reference.
func (q *Query) SelectRelevance(s fts.Search, alias string) *Query {
	q.relevance = append(q.relevance, relevanceSelect{search: s, alias: alias})
	return q
}

// SelectHighlight adds column, one of the index's, to the SELECT list as
// alias, with the words s matches marked: scan it into an fts.Highlight and
// render it with Highlight.HTML or Highlight.Fragments, which escape the
// text. PostgreSQL marks stems as the search matches them (ts_headline);
// MySQL marks the searched words and their accented forms. Both only pay for
// the rows of the page. alias must be a column reference.
func (q *Query) SelectHighlight(s fts.Search, column, alias string) *Query {
	q.relevance = append(q.relevance, relevanceSelect{search: s, alias: alias, highlight: column})
	return q
}

type relevanceSelect struct {
	search    fts.Search
	alias     string
	highlight string // column to highlight; empty selects the relevance
}

// TextIndexes lists the full-text indexes q searches, so the caller can check
// they exist before running it (the sqln manager does).
func (q *Query) TextIndexes() []*fts.Index {
	var out []*fts.Index
	for _, r := range q.relevance {
		out = appendIndex(out, r.search.Index())
	}
	out = appendTextIndexes(out, q.where)
	out = appendTextIndexes(out, q.having)
	for _, o := range q.order {
		if o.search != nil {
			out = appendIndex(out, o.search.Index())
		}
	}
	return out
}

// TextIndexes lists the full-text indexes the predicates search.
func TextIndexes(predicates []Predicate) []*fts.Index {
	return appendTextIndexes(nil, predicates)
}

func appendTextIndexes(out []*fts.Index, predicates []Predicate) []*fts.Index {
	for _, p := range predicates {
		if p.search != nil {
			out = appendIndex(out, p.search.Index())
		}
		out = appendTextIndexes(out, p.children)
	}
	return out
}

func appendIndex(out []*fts.Index, idx *fts.Index) []*fts.Index {
	if idx == nil {
		return out
	}
	for _, have := range out {
		if have == idx {
			return out
		}
	}
	return append(out, idx)
}

type textKind uint8

const (
	textMatch textKind = iota
	textRank
	textHighlight
)

// textExpr binds the search strings of s and renders its match condition,
// relevance, or the highlighted column.
func (b *builder) textExpr(s *fts.Search, kind textKind, column string) string {
	t, err := b.textTarget(s)
	if err == nil {
		var expr string
		if expr, err = t.render(kind, column, b.nextParam); err == nil {
			return expr
		}
	}
	b.fail(err)
	return ""
}

// textTarget is what renders a search: the dialect, the index, the
// qualifier of its columns and the parsed search.
type textTarget struct {
	fd        driver.FullTextDialect
	def       *driver.TextIndex
	qualifier string
	q         driver.TextQuery
}

func (b *builder) textTarget(s *fts.Search) (textTarget, error) {
	fd, ok := b.dialect.(driver.FullTextDialect)
	if !ok {
		return textTarget{}, fmt.Errorf("%w: %w: %T", ErrInvalidValue, fts.ErrUnsupported, b.dialect)
	}
	q, err := s.Query()
	if err != nil {
		return textTarget{}, fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	qualifier, err := b.qualifier(s)
	if err != nil {
		return textTarget{}, err
	}
	return textTarget{fd: fd, def: s.Index().Definition(), qualifier: qualifier, q: q}, nil
}

func (t textTarget) render(kind textKind, column string, bind func(any) string) (string, error) {
	var expr string
	var ok bool
	switch kind {
	case textRank:
		expr, ok = t.fd.TextRank(t.def, t.qualifier, t.q, bind)
	case textHighlight:
		if !slices.ContainsFunc(t.def.Columns, func(c driver.TextColumn) bool { return c.Name == column }) {
			return "", fmt.Errorf("%w: %q is not a column of full-text index %s", ErrInvalidField, column, t.def.Name)
		}
		expr, ok = t.fd.TextHighlight(t.def, t.qualifier, column, t.q, bind)
	default:
		expr, ok = t.fd.TextMatch(t.def, t.qualifier, t.q, bind)
	}
	if !ok {
		return "", fmt.Errorf("%w: %w", ErrInvalidValue, fts.ErrEmptySearch)
	}
	return expr, nil
}

// writeMatch writes the full-text condition of p, OR'ed with its equality
// columns (MatchOrEqual). The first match written is kept for
// BuildClauseRanked.
func (b *builder) writeMatch(p Predicate) {
	r := &textRanking{}
	parts := make([]string, 0, 1+len(p.exact))
	t, err := b.textTarget(p.search)
	if err == nil {
		var expr string
		if expr, err = t.render(textMatch, "", r.bind(b.nextParam)); err == nil {
			r.target = t
			parts = append(parts, expr)
		}
	}
	if err != nil && (len(p.exact) == 0 || !errors.Is(err, fts.ErrEmptySearch)) {
		b.fail(err)
		return
	}
	if len(p.exact) > 0 {
		r.exact = b.equalAny(p.exact, p.value)
		if r.exact == nil {
			return
		}
		parts = append(parts, r.exact...)
	}
	if len(parts) == 1 {
		b.write(parts[0])
	} else {
		b.write("(", strings.Join(parts, " OR "), ")")
	}
	if b.ranking == nil {
		b.ranking = r
	}
}

// equalAny renders, per column, the column equal to one of values: one
// array parameter shared by every column where the dialect binds arrays,
// else an IN list per column. nil after a failure, recorded in b.
func (b *builder) equalAny(columns []string, values any) []string {
	for _, c := range columns {
		if !b.checkField(c, false) {
			return nil
		}
	}
	out := make([]string, len(columns))
	if ad, ok := b.dialect.(driver.ArrayDialect); ok && isTypedSlice(values) {
		param := b.nextParam(values)
		for i, c := range columns {
			out[i] = ad.ArrayMembership(c, param, false)
		}
		return out
	}
	list, _ := toSlice(values)
	for i, c := range columns {
		params := make([]string, len(list))
		for j, v := range list {
			params[j] = b.nextParam(v)
		}
		out[i] = c + " IN (" + strings.Join(params, ", ") + ")"
	}
	return out
}

// textRanking is what the first match of a clause bound, so its rows can be
// ordered without binding anything again.
type textRanking struct {
	target textTarget // zero when only the equality was written
	bound  []boundText
	exact  []string // the equality conditions written
}

type boundText struct{ value, param string }

// bind records the search strings bind binds.
func (r *textRanking) bind(bind func(any) string) func(any) string {
	return func(v any) string {
		param := bind(v)
		if s, ok := v.(string); ok {
			r.bound = append(r.bound, boundText{s, param})
		}
		return param
	}
}

// order ranks the rows best first: an equality hit, then the relevance. It
// reads the placeholders the match bound, so it is nil when the dialect's
// placeholders are positional (?), where each one consumes a new parameter.
func (r *textRanking) order(d driver.FilterDialect) []string {
	if r == nil || d.Param(1) == d.Param(2) {
		return nil
	}
	var order []string
	if len(r.exact) > 0 {
		// IS TRUE: a NULL column makes the condition NULL, which DESC sorts first.
		order = append(order, "("+strings.Join(r.exact, " OR ")+") IS TRUE "+DESC)
	}
	if r.target.fd == nil {
		return order
	}
	reused := true
	rank, err := r.target.render(textRank, "", func(v any) string {
		if s, ok := v.(string); ok {
			for _, b := range r.bound {
				if b.value == s {
					return b.param
				}
			}
		}
		reused = false
		return ""
	})
	if err == nil && reused {
		order = append(order, rank+" "+DESC)
	}
	return order
}

// qualifier is the alias set by Search.On, else the alias of the index's
// table among the query's FROM and JOIN tables. A bare clause (BuildClause)
// has no tables: its columns stay unqualified.
func (b *builder) qualifier(s *fts.Search) (string, error) {
	if q := s.Qualifier(); q != "" {
		if !driver.IsIdentifier(q) {
			return "", fmt.Errorf("%w: search qualifier %q is not an alias", ErrInvalidField, q)
		}
		return q, nil
	}
	if b.tables == nil {
		return "", nil
	}
	idx := s.Index()
	switch qs := b.tables[idx.Table()]; len(qs) {
	case 1:
		return qs[0], nil
	case 0:
		return "", fmt.Errorf("%w: table %s of full-text index %s is not in the query; set Search.On", ErrInvalidField, idx.Table(), idx.Name())
	default:
		return "", fmt.Errorf("%w: table %s of full-text index %s appears %d times; set Search.On", ErrInvalidField, idx.Table(), idx.Name(), len(qs))
	}
}
