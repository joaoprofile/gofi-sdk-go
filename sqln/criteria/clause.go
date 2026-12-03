package criteria

import (
	"strings"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver"
)

// BuildClause compiles a predicate slice into a SQL WHERE fragment and its bound parameters.
// It fails with ErrInvalidField when a field is not a column reference.
func BuildClause(predicates []Predicate, d driver.FilterDialect) (string, []any, error) {
	return BuildClauseAfter(nil, predicates, d)
}

// BuildClauseAfter numbers placeholders after args, the parameters the
// surrounding query already binds, and returns args followed by the new ones.
func BuildClauseAfter(args []any, predicates []Predicate, d driver.FilterDialect) (string, []any, error) {
	clause, params, _, err := BuildClauseRanked(args, predicates, d)
	return clause, params, err
}

// BuildClauseRanked is BuildClauseAfter that also returns the ORDER BY
// expressions ranking the rows by the first Match or MatchOrEqual of
// predicates, best first: an equality hit, then the relevance. They reuse
// the placeholders the match bound and add no parameter, so a count built
// from the same clause binds the same parameters. order is nil without a
// match, or when the dialect's placeholders are positional (MySQL's ?),
// which cannot be read twice.
func BuildClauseRanked(args []any, predicates []Predicate, d driver.FilterDialect) (clause string, params []any, order []string, err error) {
	var sb strings.Builder
	b := newBuilder(d, &sb)
	b.params = append(make([]any, 0, len(args)+len(predicates)), args...)
	b.writeClause(predicates)
	if b.err != nil {
		return "", nil, nil, b.err
	}
	return sb.String(), b.params, b.ranking.order(d), nil
}
