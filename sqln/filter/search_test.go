package filter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/mysql"
	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/postgres"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
)

var productSearch = fts.MustIndex("products", fts.Spec{
	Name: "ftx_products", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese,
})

var catalog = Mapping{
	"q":    {Search: productSearch, SearchOn: "p", Ops: []string{Search}},
	"auto": {Search: productSearch, SearchOn: "p", SearchMode: fts.Prefix},
	"name": {Column: "p.name", Ops: Text},
}

func TestBuild_Search(t *testing.T) {
	fs := NewFilters().Add(NewFilter("q", Search, `cafe -"de vidro"`), AND(), NewFilter("auto", Search, "exp"))
	qp, err := Build("SELECT * FROM products p WHERE p.tenant_id = $1", []any{"t-1"}, fs, catalog, postgres.PostgresDialect{})
	require.NoError(t, err)
	assert.Equal(t, "SELECT * FROM products p WHERE p.tenant_id = $1 AND ( "+
		"p.ftx_products_tsv @@ to_tsquery('portuguese'::regconfig, $2) AND "+
		"p.ftx_products_tsv @@ to_tsquery('portuguese'::regconfig, $3) )", qp.Query)
	assert.Equal(t, []any{"t-1", "'cafe' & !('de' <-> 'vidro')", "'exp':*"}, qp.Params)
	assert.Equal(t, []*fts.Index{productSearch}, qp.Indexes)
}

func TestBuild_SearchRejects(t *testing.T) {
	pg := postgres.PostgresDialect{}
	build := func(f *Filter) error {
		_, err := Build("SELECT * FROM products p WHERE 1=1", nil, NewFilters().Add(f), catalog, pg)
		return err
	}
	// SEARCH only exists on a field mapped to an index.
	err := build(NewFilter("name", Search, "cafe"))
	assert.ErrorIs(t, err, ErrInvalidFilter)
	assert.ErrorContains(t, err, `condition "SEARCH" is not allowed`)
	_, err = Build("SELECT 1 WHERE 1=1", nil, NewFilters().Add(NewFilter("name", Search, "cafe")), Allow("name"), pg)
	assert.ErrorContains(t, err, "has no full-text index")

	// A search-only field has no column for other conditions.
	assert.ErrorContains(t, build(NewFilter("q", Contains, "cafe")), `condition "LIKE" is not allowed`)
	assert.ErrorContains(t, build(NewFilter("auto", Eq, "cafe")), "invalid column")

	assert.ErrorContains(t, build(NewFilter("q", Search, 42)), "requires a string")
	assert.ErrorContains(t, build(NewFilter("q", Search, strings.Repeat("a", DefaultMaxLikeLength+1))), "exceeds")

	err = build(NewFilter("q", Search, "!!!"))
	assert.ErrorIs(t, err, ErrInvalidFilter)
	assert.ErrorIs(t, err, fts.ErrEmptySearch, "callers can tell an empty search from a bad request")
}

var codes = Mapping{
	"q":    {Search: productSearch, SearchOn: "p", SearchMode: fts.Auto, SearchExact: []string{"p.sku", "p.sku_marketplace"}},
	"name": {Column: "p.name", Ops: Text, Sortable: true},
}

const (
	tenantBase = "SELECT * FROM products p WHERE p.tenant_id = $1"
	pgMatch    = "p.ftx_products_tsv @@ to_tsquery('portuguese'::regconfig, "
	pgRank     = "ts_rank_cd(p.ftx_products_tsv, to_tsquery('portuguese'::regconfig, "
)

func sorted(sortField string, filters ...*Filter) *Filters {
	fs := NewFilters().Add(filters...)
	fs.Params.SortField = sortField
	return fs
}

func TestBuild_SearchOrder(t *testing.T) {
	tests := []struct {
		name   string
		m      Mapping
		fs     *Filters
		query  string
		params []any
		order  []string
	}{
		{
			name:   "no sort field ranks by relevance",
			m:      catalog,
			fs:     sorted("", NewFilter("q", Search, "cafe")),
			query:  tenantBase + " AND ( " + pgMatch + "$2) )",
			params: []any{"t-1", "'cafe'"},
			order:  []string{pgRank + "$2)) DESC"},
		},
		{
			name:   "sort field relevance",
			m:      catalog,
			fs:     sorted(Relevance, NewFilter("q", Search, "cafe")),
			query:  tenantBase + " AND ( " + pgMatch + "$2) )",
			params: []any{"t-1", "'cafe'"},
			order:  []string{pgRank + "$2)) DESC"},
		},
		{
			name:   "a chosen sort field keeps its order",
			m:      codes,
			fs:     sorted("name", NewFilter("q", Search, "AB-12")),
			query:  tenantBase + " AND ( (" + pgMatch + "$2) OR p.sku = ANY($3) OR p.sku_marketplace = ANY($3)) )",
			params: []any{"t-1", "'ab':* & '12':*", []string{"AB-12", "ab-12"}},
		},
		{
			name: "the first of several searches ranks",
			m:    catalog,
			fs:   sorted("", NewFilter("name", Contains, "x"), AND(), NewFilter("auto", Search, "exp"), AND(), NewFilter("q", Search, "cafe")),
			query: tenantBase + " AND ( p.name ILIKE $2 ESCAPE '!' AND " + pgMatch + "$3) AND " +
				pgMatch + "$4) )",
			params: []any{"t-1", "%x%", "'exp':*", "'cafe'"},
			order:  []string{pgRank + "$3)) DESC"},
		},
		{
			name:   "single word: exact hits first, then relevance",
			m:      codes,
			fs:     sorted("", NewFilter("q", Search, " Ab-12 ")),
			query:  tenantBase + " AND ( (" + pgMatch + "$2) OR p.sku = ANY($3) OR p.sku_marketplace = ANY($3)) )",
			params: []any{"t-1", "'ab':* & '12':*", []string{"Ab-12", "AB-12", "ab-12"}},
			order: []string{
				"(p.sku = ANY($3) OR p.sku_marketplace = ANY($3)) IS TRUE DESC",
				pgRank + "$2)) DESC",
			},
		},
		{
			name:   "several words: no exact comparison",
			m:      codes,
			fs:     sorted("", NewFilter("q", Search, "camis azu")),
			query:  tenantBase + " AND ( " + pgMatch + "$2) )",
			params: []any{"t-1", "'camis':* & 'azu':*"},
			order:  []string{pgRank + "$2)) DESC"},
		},
		{
			name:   "no searchable word keeps the exact comparison alone",
			m:      codes,
			fs:     sorted("", NewFilter("q", Search, "a")),
			query:  tenantBase + " AND ( (p.sku = ANY($2) OR p.sku_marketplace = ANY($2)) )",
			params: []any{"t-1", []string{"a", "A"}},
			order:  []string{"(p.sku = ANY($2) OR p.sku_marketplace = ANY($2)) IS TRUE DESC"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			qp, err := Build(tenantBase, []any{"t-1"}, tt.fs, tt.m, postgres.PostgresDialect{})
			require.NoError(t, err)
			assert.Equal(t, tt.query, qp.Query)
			assert.Equal(t, tt.params, qp.Params)
			assert.Equal(t, tt.order, qp.Order)
		})
	}
}

// The order reuses the placeholders of the predicate: a count built from the
// same filters binds exactly the same parameters.
func TestBuild_SearchOrderAddsNoParameter(t *testing.T) {
	fs := sorted("", NewFilter("name", Eq, "x"), AND(), NewFilter("q", Search, "AB-12"))
	page, err := Build("SELECT p.id FROM products p WHERE p.tenant_id = $1", []any{"t-1"}, fs, codes, postgres.PostgresDialect{})
	require.NoError(t, err)
	count, err := Build("SELECT count(*) FROM products p WHERE p.tenant_id = $1", []any{"t-1"}, fs, codes, postgres.PostgresDialect{})
	require.NoError(t, err)
	assert.Equal(t, page.Params, count.Params)
	assert.Len(t, page.Params, 4)
	assert.Equal(t, []string{
		"(p.sku = ANY($4) OR p.sku_marketplace = ANY($4)) IS TRUE DESC",
		pgRank + "$3)) DESC",
	}, page.Order)
}

// MySQL's ? placeholders are positional: each one reads the next parameter,
// so the order cannot reuse the predicate's. Binding the search again would
// make the parameters of the page and of its count differ, so no Order is
// returned and the rows keep the page's sort. The exact comparison binds its
// values per column.
func TestBuild_SearchOrderMySQL(t *testing.T) {
	qp, err := Build("SELECT * FROM products p WHERE p.tenant_id = ?", []any{"t-1"},
		sorted("", NewFilter("q", Search, "Camiseta")), codes, mysql.MySQLDialect{})
	require.NoError(t, err)
	assert.Equal(t, "SELECT * FROM products p WHERE p.tenant_id = ? AND ( (MATCH(p.name) AGAINST (? IN BOOLEAN MODE)"+
		" OR p.sku IN (?, ?, ?) OR p.sku_marketplace IN (?, ?, ?)) )", qp.Query)
	assert.Equal(t, []any{"t-1", "+camiseta*", "Camiseta", "CAMISETA", "camiseta", "Camiseta", "CAMISETA", "camiseta"}, qp.Params)
	assert.Empty(t, qp.Order)
}

func TestBuild_SearchExactRejectsInvalidColumn(t *testing.T) {
	bad := Mapping{"q": {Search: productSearch, SearchExact: []string{"p.sku", "1=1 OR p.secret"}}}
	_, err := Build("SELECT 1 WHERE 1=1", nil, NewFilters().Add(NewFilter("q", Search, "cafe")), bad, postgres.PostgresDialect{})
	assert.ErrorIs(t, err, ErrInvalidFilter)
	assert.ErrorContains(t, err, "invalid exact column")
}

func TestSortColumn_Relevance(t *testing.T) {
	col, err := catalog.SortColumn(Relevance)
	require.NoError(t, err)
	assert.Empty(t, col, "the page gets no column sort from it")

	_, err = Allow("p.name").SortColumn(Relevance)
	assert.ErrorIs(t, err, ErrInvalidFilter, "only a mapping with a search field ranks")

	named := Mapping{Relevance: {Column: "p.score", Sortable: true}, "q": {Search: productSearch}}
	col, err = named.SortColumn(Relevance)
	require.NoError(t, err)
	assert.Equal(t, "p.score", col, "a mapped name wins")
	qp, err := Build("SELECT 1 WHERE 1=1", nil, sorted(Relevance, NewFilter("q", Search, "cafe")), named, postgres.PostgresDialect{})
	require.NoError(t, err)
	assert.Empty(t, qp.Order)
}
