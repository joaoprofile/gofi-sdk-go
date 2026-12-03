package filter

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/joaoprofile/gofi-sdk-go/sqln/criteria"
	"github.com/joaoprofile/gofi-sdk-go/sqln/driver"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
)

// ErrInvalidFilter is wrapped by Build for every rejected filter or sort.
var ErrInvalidFilter = errors.New("sqln/filter: invalid filter")

// Mapping is the allowlist of a dynamic query: the names an API accepts,
// each bound to the column it filters. Fields outside the mapping are
// rejected, so clients cannot probe columns that are never returned (for
// example password_hash LIKE 'a%').
type Mapping map[string]Field

// Field describes one filterable name. Column is never serialized, so the
// mapping can be sent to a frontend to build filter screens.
type Field struct {
	// Column is the SQL column expression, e.g. "o.created_at".
	Column string `json:"-"`
	// Ops lists the accepted conditions; empty accepts every operator.
	Ops []string `json:"ops,omitempty"`
	// Sortable allows the name as a sort field.
	Sortable bool `json:"sortable,omitempty"`

	// Search maps the name to a full-text index, the only way the SEARCH
	// condition is accepted. Column may stay empty for a search-only name.
	Search *fts.Index `json:"-"`
	// SearchMode reads the value; fts.Websearch by default, fts.Auto for a
	// search box that reads operators only when the text uses them.
	SearchMode fts.Mode `json:"-"`
	// SearchOn is the alias of the index's table in the base query; empty
	// leaves the indexed columns unqualified.
	SearchOn string `json:"-"`
	// SearchExact lists column references also compared by equality with a
	// single-word value, as typed, upper-cased and lower-cased, so a code the
	// full-text parser splits is still found (criteria.MatchOrEqual). An
	// equality hit ranks first when the rows are ordered by relevance.
	SearchExact []string `json:"-"`

	// UI metadata, passed through untouched.
	Label      string `json:"label,omitempty"`
	FilterType string `json:"filterType,omitempty"`
	SearchType string `json:"searchType,omitempty"`
	Content    any    `json:"content,omitempty"`
}

// Operator sets for Field.Ops.
var (
	Equality = []string{Eq, NotEqual, In, NotIn, IsNull, IsNotNull}
	Range    = []string{Eq, NotEqual, Less, LessOrEqual, Greater, GreaterOrEqual, Between, IsNull, IsNotNull}
	Text     = []string{Eq, NotEqual, In, NotIn, Contains, NotContains, Like, NotLike, IsNull, IsNotNull}
)

// Allow maps each column to itself with every operator and sorting enabled.
// It keeps the names clients already send while adding the allowlist; move
// to API names (Mapping{"created": {Column: "o.created_at"}}) when the
// contract can change.
func Allow(columns ...string) Mapping {
	m := make(Mapping, len(columns))
	for _, c := range columns {
		m[c] = Field{Column: c, Sortable: true}
	}
	return m
}

// Build appends the filters to base, which must end inside a WHERE clause,
// as "base AND ( … )". Placeholders continue after args, the parameters base
// already binds, and the returned Params are args followed by the filter
// values. Any filter outside m, or otherwise invalid, rejects the whole set.
// A nil dialect uses the active global connection. Requests above the
// bounds (DefaultMaxFilters, DefaultMaxInValues, DefaultMaxLikeLength, or
// opts) are rejected with ErrInvalidFilter. With a SEARCH condition and no
// sort field (or Relevance), Order ranks the rows by the first one.
func Build(base string, args []any, filters *Filters, m Mapping, dialect FilterDialect, opts ...Option) (*QueryParam, error) {
	if dialect == nil {
		dialect = activeDialect()
	}
	if filters == nil || len(filters.Filters) == 0 {
		return &QueryParam{Query: base, Params: args}, nil
	}
	lim := newLimits(opts)
	if n := countConditions(filters.Filters); n > lim.maxFilters {
		return nil, fmt.Errorf("%w: %d conditions exceed the limit of %d", ErrInvalidFilter, n, lim.maxFilters)
	}

	var errs []error
	if err := validateLogicalPlacement(filters.Filters); err != nil {
		errs = append(errs, fmt.Errorf("%w: %w", ErrInvalidFilter, err))
	}
	predicates := make([]criteria.Predicate, 0, len(filters.Filters))
	for i, f := range filters.Filters {
		p, err := m.checkedPredicate(f, lim)
		if err != nil {
			errs = append(errs, fmt.Errorf("%w at %d: %w", ErrInvalidFilter, i, err))
			continue
		}
		predicates = append(predicates, p)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	clause, params, order, err := criteria.BuildClauseRanked(args, predicates, dialect)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidFilter, err)
	}
	qp := &QueryParam{Query: base + " AND ( " + clause + " )", Params: params, Indexes: criteria.TextIndexes(predicates)}
	if m.byRelevance(filters.Params) {
		qp.Order = order
	}
	return qp, nil
}

// checkedPredicate enforces lim on a condition filter, then resolves it.
func (m Mapping) checkedPredicate(f *Filter, lim limits) (criteria.Predicate, error) {
	if f != nil && f.LogicalOperator == "" {
		if err := lim.check(f); err != nil {
			return criteria.Predicate{}, err
		}
	}
	return m.predicate(f)
}

// predicate resolves f through the mapping before building it.
func (m Mapping) predicate(f *Filter) (criteria.Predicate, error) {
	if f == nil {
		return criteria.Predicate{}, errors.New("nil filter")
	}
	if f.LogicalOperator != "" {
		p, ok := filterToPredicate(f)
		if !ok {
			return p, fmt.Errorf(errMsgInvalidLogicalOp, f.LogicalOperator)
		}
		return p, nil
	}
	field, ok := m[f.Field]
	if !ok {
		return criteria.Predicate{}, fmt.Errorf("field %q is not in the mapping", f.Field)
	}
	cond := f.Condition
	if f.Value == nil && cond == "" {
		cond = IsNull
	}
	if len(field.Ops) > 0 && !slices.Contains(field.Ops, cond) {
		return criteria.Predicate{}, fmt.Errorf("condition %q is not allowed for field %q", cond, f.Field)
	}
	if cond == Search {
		return field.searchPredicate(f)
	}
	if !driver.IsIdentifier(field.Column) {
		return criteria.Predicate{}, fmt.Errorf("mapping for %q has an invalid column %q", f.Field, field.Column)
	}
	resolved := *f
	resolved.Field = field.Column
	p, ok := filterToPredicate(&resolved)
	if !ok {
		return p, fmt.Errorf("field %q: invalid condition %q or value", f.Field, f.Condition)
	}
	return p, nil
}

// searchPredicate matches the value on the field's full-text index and, for
// a single word, by equality on the SearchExact columns.
func (field Field) searchPredicate(f *Filter) (criteria.Predicate, error) {
	if field.Search == nil {
		return criteria.Predicate{}, fmt.Errorf("field %q has no full-text index", f.Field)
	}
	term, ok := f.Value.(string)
	if !ok {
		return criteria.Predicate{}, fmt.Errorf("field %q: SEARCH requires a string", f.Field)
	}
	for _, c := range field.SearchExact {
		if !driver.IsIdentifier(c) {
			return criteria.Predicate{}, fmt.Errorf("mapping for %q has an invalid exact column %q", f.Field, c)
		}
	}
	s := field.Search.Search(term).Mode(field.SearchMode).On(field.SearchOn)
	if len(field.SearchExact) > 0 {
		return criteria.MatchOrEqual(s, field.SearchExact, exactValues(term)), nil
	}
	return criteria.Match(s), nil
}

// exactValues are the spellings of a single-word search compared by
// equality: as typed, upper-cased and lower-cased; nil for several words.
func exactValues(term string) []string {
	w := strings.TrimSpace(term)
	if w == "" || strings.ContainsFunc(w, unicode.IsSpace) {
		return nil
	}
	values := []string{w}
	for _, v := range []string{strings.ToUpper(w), strings.ToLower(w)} {
		if !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	return values
}

// Relevance is the sort field that orders a search by relevance, as an
// empty one does (see QueryParam.Order), unless the mapping has that name.
const Relevance = "relevance"

// byRelevance reports whether the request leaves the order to the search.
func (m Mapping) byRelevance(p *FilterParams) bool {
	if p == nil || p.SortField == "" {
		return true
	}
	_, mapped := m[Relevance]
	return p.SortField == Relevance && !mapped
}

// searchable reports whether a name of m is mapped to a full-text index.
func (m Mapping) searchable() bool {
	for _, f := range m {
		if f.Search != nil {
			return true
		}
	}
	return false
}

// SortColumn resolves a sort field through the mapping; an empty field, or
// Relevance on a mapping with a search field, returns "" (the caller's
// default applies, behind the relevance order Build returns).
func (m Mapping) SortColumn(field string) (string, error) {
	if field == "" {
		return "", nil
	}
	f, ok := m[field]
	if !ok && field == Relevance && m.searchable() {
		return "", nil
	}
	if !ok || !f.Sortable {
		return "", fmt.Errorf("%w: "+errMsgInvalidSortingField, ErrInvalidFilter, field)
	}
	if !driver.IsIdentifier(f.Column) {
		return "", fmt.Errorf("%w: mapping for %q has an invalid column %q", ErrInvalidFilter, field, f.Column)
	}
	return f.Column, nil
}

// validateLogicalPlacement rejects leading, trailing and consecutive AND/OR.
func validateLogicalPlacement(filters []*Filter) error {
	if len(filters) == 0 {
		return nil
	}
	if filters[0] != nil && filters[0].LogicalOperator != "" {
		return errors.New(errMsgLeadingLogicalOp)
	}
	if last := filters[len(filters)-1]; last != nil && last.LogicalOperator != "" {
		return errors.New(errMsgTrailingLogicalOp)
	}
	for i := 1; i < len(filters); i++ {
		if filters[i] != nil && filters[i-1] != nil && filters[i].LogicalOperator != "" && filters[i-1].LogicalOperator != "" {
			return errors.New(errMsgConsecutiveLogicalOp)
		}
	}
	return nil
}
