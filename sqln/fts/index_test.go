package fts_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/mysql"
	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/oracle"
	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/postgres"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
)

func TestNewIndexRejects(t *testing.T) {
	col := []fts.Column{{Name: "name"}}
	tests := map[string]struct {
		table string
		spec  fts.Spec
	}{
		"quoted table":       {`"products"`, fts.Spec{Name: "ftx", Columns: col}},
		"injected table":     {"products; DROP", fts.Spec{Name: "ftx", Columns: col}},
		"upper-case name":    {"products", fts.Spec{Name: "Ftx", Columns: col}},
		"long name":          {"products", fts.Spec{Name: "f23456789012345678901234567890123456789012345678901234567890", Columns: col}},
		"no columns":         {"products", fts.Spec{Name: "ftx"}},
		"expression column":  {"products", fts.Spec{Name: "ftx", Columns: []fts.Column{{Name: "lower(name)"}}}},
		"repeated column":    {"products", fts.Spec{Name: "ftx", Columns: []fts.Column{{Name: "name"}, {Name: "NAME"}}}},
		"bad weight":         {"products", fts.Spec{Name: "ftx", Columns: []fts.Column{{Name: "name", Weight: 'E'}}}},
		"unknown language":   {"products", fts.Spec{Name: "ftx", Columns: col, Language: "klingon"}},
		"injected language":  {"products", fts.Spec{Name: "ftx", Columns: col, Language: "simple'::regconfig, x) --"}},
		"vector is a column": {"products", fts.Spec{Name: "ftx", Columns: col, VectorColumn: "name"}},
		"bad strategy":       {"products", fts.Spec{Name: "ftx", Columns: col, Strategy: 9}},
		"bad token size":     {"products", fts.Spec{Name: "ftx", Columns: col, MinTokenSize: 99}},
		"expression scope":   {"products", fts.Spec{Name: "ftx", Columns: col, Scope: []string{"lower(tenant_id)"}}},
		"empty scope column": {"products", fts.Spec{Name: "ftx", Columns: col, Scope: []string{""}}},
		"repeated scope":     {"products", fts.Spec{Name: "ftx", Columns: col, Scope: []string{"tenant_id", "TENANT_ID"}}},
	}
	for name, tt := range tests {
		_, err := fts.NewIndex(tt.table, tt.spec)
		assert.ErrorIs(t, err, fts.ErrInvalidIndex, name)
	}
	assert.Panics(t, func() { fts.MustIndex("products", fts.Spec{}) })
}

func TestIndexDefaults(t *testing.T) {
	idx := fts.MustIndex("shop.products", fts.Spec{Name: "ftx_products", Columns: []fts.Column{{Name: "name"}}})
	def := idx.Definition()
	assert.Equal(t, "simple", def.Language)
	assert.Equal(t, "ftx_products_tsv", def.VectorColumn)
	assert.Equal(t, fts.DefaultMinTokenSize, def.MinTokenSize)
	assert.Equal(t, fts.StoredVector, def.Strategy)
	def.Columns[0].Name = "changed"
	assert.Equal(t, "name", idx.Definition().Columns[0].Name, "Definition returns a copy")
}

func TestStatementsPostgres(t *testing.T) {
	up, down, err := fts.Statements(postgres.PostgresDialect{}, products)
	require.NoError(t, err)
	comment, err := products.Comment(postgres.PostgresDialect{})
	require.NoError(t, err)
	doc := "setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(name, '')), 'A') || " +
		"setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(description, '')), 'B')"
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS unaccent",
		"DO $$\nBEGIN\n" +
			"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = 'gofi_portuguese_unaccent') THEN\n" +
			"    CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_unaccent (COPY = portuguese);\n" +
			"    ALTER TEXT SEARCH CONFIGURATION gofi_portuguese_unaccent ALTER MAPPING FOR hword, hword_part, word WITH unaccent, portuguese_stem;\n" +
			"  END IF;\nEND $$",
		"ALTER TABLE products ADD COLUMN ftx_products_search_tsv tsvector GENERATED ALWAYS AS (" + doc + ") STORED",
		"CREATE INDEX ftx_products_search ON products USING GIN (ftx_products_search_tsv)",
		"COMMENT ON INDEX ftx_products_search IS '" + comment + "'",
	}, up)
	assert.Equal(t, []string{
		"DROP INDEX IF EXISTS ftx_products_search",
		"ALTER TABLE products DROP COLUMN IF EXISTS ftx_products_search_tsv",
	}, down)
}

func TestStatementsPostgresExpression(t *testing.T) {
	idx := fts.MustIndex("shop.items", fts.Spec{
		Name: "ftx_items", Columns: []fts.Column{{Name: "title"}}, Strategy: fts.ExpressionIndex,
	})
	up, down, err := fts.Statements(postgres.PostgresDialect{}, idx)
	require.NoError(t, err)
	require.Len(t, up, 2)
	assert.Equal(t, "CREATE INDEX ftx_items ON shop.items USING GIN ((to_tsvector('simple'::regconfig, coalesce(title, ''))))", up[0])
	assert.Contains(t, up[1], "COMMENT ON INDEX shop.ftx_items IS 'gofi-fts:v1:")
	assert.Equal(t, []string{"DROP INDEX IF EXISTS shop.ftx_items"}, down)
}

func TestStatementsMySQL(t *testing.T) {
	up, down, err := fts.Statements(mysql.MySQLDialect{}, products)
	require.NoError(t, err)
	comment, _ := products.Comment(mysql.MySQLDialect{})
	assert.Equal(t, []string{
		"ALTER TABLE products ADD FULLTEXT INDEX ftx_products_search (name, description) COMMENT '" + comment + "'",
		"ALTER TABLE products ADD FULLTEXT INDEX ftx_products_search_wa (name)",
		"ALTER TABLE products ADD FULLTEXT INDEX ftx_products_search_wb (description)",
	}, up, "one index per weight group, for the ranking")
	assert.Equal(t, []string{
		"ALTER TABLE products DROP INDEX ftx_products_search_wa",
		"ALTER TABLE products DROP INDEX ftx_products_search_wb",
		"ALTER TABLE products DROP INDEX ftx_products_search",
	}, down)

	// Same weight everywhere (or none): no group index.
	plain := mustNew(t, "products", fts.Spec{Name: "ftx_plain", Columns: []fts.Column{{Name: "name", Weight: fts.B}, {Name: "sku", Weight: fts.B}}})
	up, _, err = fts.Statements(mysql.MySQLDialect{}, plain)
	require.NoError(t, err)
	assert.Len(t, up, 1)

	// Unweighted columns rank as D, below a weighted one.
	mixed := mustNew(t, "products", fts.Spec{Name: "ftx_mixed", Columns: []fts.Column{{Name: "name", Weight: fts.A}, {Name: "sku"}, {Name: "notes", Weight: fts.D}}})
	up, _, err = fts.Statements(mysql.MySQLDialect{}, mixed)
	require.NoError(t, err)
	assert.Equal(t, "ALTER TABLE products ADD FULLTEXT INDEX ftx_mixed_wd (sku, notes)", up[2])

	_, _, err = fts.Statements(oracle.OracleDialect{}, products)
	assert.ErrorIs(t, err, fts.ErrUnsupported)
}

func TestCommentTracksTheDefinition(t *testing.T) {
	spec := fts.Spec{Name: "ftx_p", Columns: []fts.Column{{Name: "name", Weight: fts.A}}, Language: fts.Portuguese}
	base := fts.MustIndex("products", spec)
	pg := postgres.PostgresDialect{}
	my := mysql.MySQLDialect{}
	c1, _ := base.Comment(pg)
	c2, _ := fts.MustIndex("products", spec).Comment(pg)
	assert.Equal(t, c1, c2, "deterministic")
	assert.Regexp(t, `^gofi-fts:v1:[0-9a-f]{16}$`, c1)

	reweighted := spec
	reweighted.Columns = []fts.Column{{Name: "name", Weight: fts.B}}
	c3, _ := mustNew(t, "products", reweighted).Comment(pg)
	assert.NotEqual(t, c1, c3, "a weight changes the PostgreSQL document")

	m1, _ := base.Comment(my)
	m3, _ := mustNew(t, "products", reweighted).Comment(my)
	assert.Equal(t, m1, m3, "MySQL ignores weights: no migration needed")
}

func TestWriteMigration(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, fts.WriteMigration(dir, 20261014, "products_search", mysql.MySQLDialect{}, products))
	up, err := os.ReadFile(filepath.Join(dir, "20261014_products_search.up.sql"))
	require.NoError(t, err)
	assert.Contains(t, string(up), "ADD FULLTEXT INDEX ftx_products_search")
	down, err := os.ReadFile(filepath.Join(dir, "20261014_products_search.down.sql"))
	require.NoError(t, err)
	assert.Equal(t, "ALTER TABLE products DROP INDEX ftx_products_search_wa;\n\n"+
		"ALTER TABLE products DROP INDEX ftx_products_search_wb;\n\n"+
		"ALTER TABLE products DROP INDEX ftx_products_search;\n", string(down))

	assert.Error(t, fts.WriteMigration(dir, 1, "../escape", mysql.MySQLDialect{}, products))
}

// mustNew builds an index without registering it, for definitions that
// deliberately differ from a declared one.
func mustNew(t *testing.T, table string, spec fts.Spec) *fts.Index {
	t.Helper()
	idx, err := fts.NewIndex(table, spec)
	require.NoError(t, err)
	return idx
}

func TestMustIndexRegisters(t *testing.T) {
	spec := fts.Spec{Name: "ftx_registry_a", Columns: []fts.Column{{Name: "name"}}}
	a := fts.MustIndex("registry_t", spec)
	assert.Contains(t, fts.Registered(), a)
	assert.NotPanics(t, func() { fts.MustIndex("registry_t", spec) }, "the same definition twice is allowed")
	assert.Len(t, slicesFilter(fts.Registered(), "ftx_registry_a"), 1)

	other := spec
	other.Language = fts.English
	assert.PanicsWithError(t, "fts: invalid index: ftx_registry_a on registry_t is declared twice with different definitions",
		func() { fts.MustIndex("registry_t", other) })
	assert.NotPanics(t, func() { fts.MustIndex("other_table", other) }, "same name on another table")

	unregistered := mustNew(t, "registry_t", fts.Spec{Name: "ftx_registry_b", Columns: []fts.Column{{Name: "name"}}})
	assert.NotContains(t, fts.Registered(), unregistered)
}

func slicesFilter(indexes []*fts.Index, name string) []*fts.Index {
	var out []*fts.Index
	for _, idx := range indexes {
		if idx.Name() == name {
			out = append(out, idx)
		}
	}
	return out
}

func TestConcurrently(t *testing.T) {
	_, err := fts.NewIndex("products", fts.Spec{Name: "ftx_c", Columns: []fts.Column{{Name: "name"}}, Concurrently: true})
	assert.ErrorIs(t, err, fts.ErrInvalidIndex, "StoredVector rewrites the table: Concurrently needs ExpressionIndex")

	spec := fts.Spec{Name: "ftx_c", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese, Unaccent: true, Strategy: fts.ExpressionIndex}
	blocking := mustNew(t, "products", spec)
	spec.Concurrently = true
	idx := mustNew(t, "products", spec)

	pg := postgres.PostgresDialect{}
	c1, _ := blocking.Comment(pg)
	c2, _ := idx.Comment(pg)
	assert.Equal(t, c1, c2, "how the index is built is not part of what it holds")

	files, err := fts.Migrations(pg, idx)
	require.NoError(t, err)
	require.Len(t, files, 3, "configuration, then the concurrent index alone, then its comment")
	assert.Contains(t, files[0].Up, "CREATE TEXT SEARCH CONFIGURATION")
	assert.Equal(t, "SELECT 1;\n", files[0].Down, "the shared configuration is kept")
	assert.Equal(t, "CREATE INDEX CONCURRENTLY ftx_c ON products USING GIN ((to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(name, ''))));\n", files[1].Up)
	assert.Equal(t, "DROP INDEX CONCURRENTLY IF EXISTS ftx_c;\n", files[1].Down)
	assert.Equal(t, "COMMENT ON INDEX ftx_c IS '"+c2+"';\n", files[2].Up)

	_, _, err = fts.Migration(pg, idx)
	assert.ErrorContains(t, err, "several files")

	dir := t.TempDir()
	require.NoError(t, fts.WriteMigration(dir, 7, "search", pg, idx))
	for _, f := range []string{"000007_search", "000008_search_2", "000009_search_3"} {
		for _, ext := range []string{".up.sql", ".down.sql"} {
			_, err := os.Stat(filepath.Join(dir, f+ext))
			assert.NoError(t, err, f+ext)
		}
	}

	_, _, err = fts.Statements(mysql.MySQLDialect{}, idx)
	assert.ErrorIs(t, err, fts.ErrInvalidIndex)
	assert.ErrorIs(t, err, mysql.ErrConcurrentIndex)
}

func TestSuggestLexiconDDL(t *testing.T) {
	idx := mustNew(t, "shop.products", fts.Spec{Name: "ftx_p", Columns: []fts.Column{{Name: "name"}}, Suggest: true})
	assert.Equal(t, "shop.ftx_p_lex", idx.Definition().LexiconTable())

	up, down, err := fts.Statements(postgres.PostgresDialect{}, idx)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		"CREATE TABLE shop.ftx_p_lex (term text PRIMARY KEY, word text NOT NULL, ndoc integer NOT NULL)",
		"CREATE INDEX ftx_p_lexg ON shop.ftx_p_lex USING GIN (term gin_trgm_ops)",
	}, up[len(up)-3:])
	assert.Equal(t, "DROP TABLE IF EXISTS shop.ftx_p_lex", down[0], "dropped first")

	up, _, err = fts.Statements(mysql.MySQLDialect{}, idx)
	require.NoError(t, err)
	assert.Equal(t, "CREATE TABLE shop.ftx_p_lex (term VARCHAR(64) PRIMARY KEY, word VARCHAR(64) NOT NULL, ndoc INT NOT NULL, "+
		"FULLTEXT INDEX ftx_p_lexg (term) WITH PARSER ngram) DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_0900_ai_ci", up[len(up)-1])

	_, err = fts.NewIndex("products", fts.Spec{Name: "f2345678901234567890123456789012345678901234567890123456789", Columns: []fts.Column{{Name: "name"}}, Suggest: true})
	assert.ErrorIs(t, err, fts.ErrInvalidIndex, "the lexicon names must fit 63 characters")

	_, err = fts.RefreshLexicon(t.Context(), nil, postgres.PostgresDialect{}, products)
	assert.ErrorIs(t, err, fts.ErrInvalidIndex, "products has no Suggest")
	_, _, err = fts.Suggest(t.Context(), nil, postgres.PostgresDialect{}, products.Search("x"))
	assert.ErrorIs(t, err, fts.ErrInvalidIndex)
}

var prefixProducts = fts.MustIndex("products", fts.Spec{
	Name:          "ftx_products_prefix",
	Columns:       []fts.Column{{Name: "name", Weight: fts.A}, {Name: "sku"}},
	Language:      fts.Portuguese,
	Unaccent:      true,
	PrefixLexemes: true,
})

func TestStatementsPostgresPrefixLexemes(t *testing.T) {
	pg := postgres.PostgresDialect{}
	up, down, err := fts.Statements(pg, prefixProducts)
	require.NoError(t, err)
	comment, err := prefixProducts.Comment(pg)
	require.NoError(t, err)
	doc := "setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(name, '')), 'A') || " +
		"to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(sku, '')) || " +
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(name, '')), 'A') || " +
		"to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(sku, ''))"
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS unaccent",
		"DO $$\nBEGIN\n" +
			"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = 'gofi_portuguese_unaccent') THEN\n" +
			"    CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_unaccent (COPY = portuguese);\n" +
			"    ALTER TEXT SEARCH CONFIGURATION gofi_portuguese_unaccent ALTER MAPPING FOR hword, hword_part, word WITH unaccent, portuguese_stem;\n" +
			"  END IF;\nEND $$",
		"DO $$\nBEGIN\n" +
			"  IF NOT EXISTS (SELECT 1 FROM pg_ts_dict WHERE dictname = 'gofi_portuguese_prefix_dict') THEN\n" +
			"    CREATE TEXT SEARCH DICTIONARY gofi_portuguese_prefix_dict (TEMPLATE = simple, STOPWORDS = portuguese);\n" +
			"  END IF;\n" +
			"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = 'gofi_portuguese_prefix_unaccent') THEN\n" +
			"    CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_prefix_unaccent (COPY = portuguese);\n" +
			"    ALTER TEXT SEARCH CONFIGURATION gofi_portuguese_prefix_unaccent ALTER MAPPING FOR asciiword, word, numword, " +
			"asciihword, hword, numhword, hword_asciipart, hword_part, hword_numpart WITH unaccent, gofi_portuguese_prefix_dict;\n" +
			"  END IF;\nEND $$",
		"ALTER TABLE products ADD COLUMN ftx_products_prefix_tsv tsvector GENERATED ALWAYS AS (" + doc + ") STORED",
		"CREATE INDEX ftx_products_prefix ON products USING GIN (ftx_products_prefix_tsv)",
		"COMMENT ON INDEX ftx_products_prefix IS '" + comment + "'",
	}, up)
	assert.Equal(t, []string{
		"DROP INDEX IF EXISTS ftx_products_prefix",
		"ALTER TABLE products DROP COLUMN IF EXISTS ftx_products_prefix_tsv",
	}, down, "the configurations are shared: down keeps them")

	// Without Unaccent the configuration reads accents as written; a
	// language without a stopword file gets a dictionary without one.
	plain := mustNew(t, "items", fts.Spec{Name: "ftx_items", Columns: []fts.Column{{Name: "title"}},
		Language: "basque", Strategy: fts.ExpressionIndex, PrefixLexemes: true})
	up, _, err = fts.Statements(pg, plain)
	require.NoError(t, err)
	assert.Equal(t, "DO $$\nBEGIN\n"+
		"  IF NOT EXISTS (SELECT 1 FROM pg_ts_dict WHERE dictname = 'gofi_basque_prefix_dict') THEN\n"+
		"    CREATE TEXT SEARCH DICTIONARY gofi_basque_prefix_dict (TEMPLATE = simple);\n"+
		"  END IF;\n"+
		"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = 'gofi_basque_prefix') THEN\n"+
		"    CREATE TEXT SEARCH CONFIGURATION gofi_basque_prefix (COPY = basque);\n"+
		"    ALTER TEXT SEARCH CONFIGURATION gofi_basque_prefix ALTER MAPPING FOR asciiword, word, numword, "+
		"asciihword, hword, numhword, hword_asciipart, hword_part, hword_numpart WITH gofi_basque_prefix_dict;\n"+
		"  END IF;\nEND $$", up[0])
	assert.Equal(t, "CREATE INDEX ftx_items ON items USING GIN ((to_tsvector('basque'::regconfig, coalesce(title, '')) || "+
		"to_tsvector('gofi_basque_prefix'::regconfig, coalesce(title, ''))))", up[1])
}

func TestPrefixLexemesComment(t *testing.T) {
	spec := fts.Spec{Name: "ftx_p", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese}
	withPrefix := spec
	withPrefix.PrefixLexemes = true
	pg, my := postgres.PostgresDialect{}, mysql.MySQLDialect{}

	c1, _ := mustNew(t, "products", spec).Comment(pg)
	c2, _ := mustNew(t, "products", withPrefix).Comment(pg)
	assert.NotEqual(t, c1, c2, "the prefix configuration and the document are in the hash")

	m1, _ := mustNew(t, "products", spec).Comment(my)
	m2, _ := mustNew(t, "products", withPrefix).Comment(my)
	assert.Equal(t, m1, m2, "a no-op on MySQL: no migration needed")

	spec.Language, withPrefix.Language = fts.Simple, fts.Simple
	assert.False(t, mustNew(t, "products", withPrefix).Definition().PrefixLexemes, "simple does not stem")
	s1, _ := mustNew(t, "products", spec).Comment(pg)
	s2, _ := mustNew(t, "products", withPrefix).Comment(pg)
	assert.Equal(t, s1, s2)
}

func TestScope(t *testing.T) {
	pg := postgres.PostgresDialect{}
	spec := fts.Spec{
		Name:          "ftx_product_search",
		Columns:       []fts.Column{{Name: "sku_marketplace", Weight: fts.A}, {Name: "sku", Weight: fts.A}, {Name: "title", Weight: fts.B}},
		Language:      fts.Portuguese,
		Unaccent:      true,
		PrefixLexemes: true,
		Scope:         []string{"core_company_id"},
	}
	idx := mustNew(t, "product", spec)
	up, down, err := fts.Statements(pg, idx)
	require.NoError(t, err)
	comment, err := idx.Comment(pg)
	require.NoError(t, err)
	require.Len(t, up, 7)
	assert.Equal(t, "CREATE EXTENSION IF NOT EXISTS unaccent", up[0])
	assert.Contains(t, up[1], "CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_unaccent")
	assert.Contains(t, up[2], "CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_prefix_unaccent")
	doc := "setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(sku_marketplace, '')), 'A') || " +
		"setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(sku, '')), 'A') || " +
		"setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(title, '')), 'B') || " +
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(sku_marketplace, '')), 'A') || " +
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(sku, '')), 'A') || " +
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(title, '')), 'B')"
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS btree_gin",
		"ALTER TABLE product ADD COLUMN ftx_product_search_tsv tsvector GENERATED ALWAYS AS (" + doc + ") STORED",
		"CREATE INDEX ftx_product_search ON product USING GIN (core_company_id, ftx_product_search_tsv)",
		"COMMENT ON INDEX ftx_product_search IS '" + comment + "'",
	}, up[3:], "the scope columns come before the document")
	assert.Equal(t, []string{
		"DROP INDEX IF EXISTS ftx_product_search",
		"ALTER TABLE product DROP COLUMN IF EXISTS ftx_product_search_tsv",
	}, down, "the extension is shared: down keeps it")

	unscoped := spec
	unscoped.Scope = nil
	plain := mustNew(t, "product", unscoped)
	c, err := plain.Comment(pg)
	require.NoError(t, err)
	assert.NotEqual(t, comment, c, "the scope is in the hash: an index built without it is outdated")
	plainUp, _, err := fts.Statements(pg, plain)
	require.NoError(t, err)
	assert.NotContains(t, plainUp, "CREATE EXTENSION IF NOT EXISTS btree_gin")
	assert.Contains(t, plainUp, "CREATE INDEX ftx_product_search ON product USING GIN (ftx_product_search_tsv)")

	reordered := spec
	reordered.Scope = []string{"core_company_id", "core_account_id"}
	c2, _ := mustNew(t, "product", reordered).Comment(pg)
	reordered.Scope = []string{"core_account_id", "core_company_id"}
	c3, _ := mustNew(t, "product", reordered).Comment(pg)
	assert.NotEqual(t, c2, c3, "the column order is part of the index")

	def := idx.Definition()
	def.Scope[0] = "changed"
	assert.Equal(t, []string{"core_company_id"}, idx.Definition().Scope, "Definition returns a copy")

	_, _, err = fts.Statements(mysql.MySQLDialect{}, idx)
	assert.ErrorIs(t, err, fts.ErrInvalidIndex)
	assert.ErrorIs(t, err, mysql.ErrScopedIndex, "a FULLTEXT index holds only the searched columns")
	_, err = idx.Comment(mysql.MySQLDialect{})
	assert.ErrorIs(t, err, mysql.ErrScopedIndex)
	assert.ErrorIs(t, fts.Check(t.Context(), openCatalog(t, &catalog{}), mysql.MySQLDialect{}, idx), mysql.ErrScopedIndex,
		"the startup check refuses it before reading the catalog")
}

func TestScopeExpressionIndex(t *testing.T) {
	pg := postgres.PostgresDialect{}
	spec := fts.Spec{Name: "ftx_items", Columns: []fts.Column{{Name: "title"}}, Strategy: fts.ExpressionIndex, Scope: []string{"tenant_id", "region"}}
	idx := mustNew(t, "shop.items", spec)
	up, down, err := fts.Statements(pg, idx)
	require.NoError(t, err)
	comment, err := idx.Comment(pg)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS btree_gin",
		"CREATE INDEX ftx_items ON shop.items USING GIN (tenant_id, region, (to_tsvector('simple'::regconfig, coalesce(title, ''))))",
		"COMMENT ON INDEX shop.ftx_items IS '" + comment + "'",
	}, up)
	assert.Equal(t, []string{"DROP INDEX IF EXISTS shop.ftx_items"}, down)

	spec.Language, spec.PrefixLexemes = fts.Portuguese, true
	prefixed := mustNew(t, "shop.items", spec)
	up, _, err = fts.Statements(pg, prefixed)
	require.NoError(t, err)
	require.Len(t, up, 4)
	assert.Contains(t, up[0], "CREATE TEXT SEARCH CONFIGURATION gofi_portuguese_prefix")
	assert.Equal(t, "CREATE EXTENSION IF NOT EXISTS btree_gin", up[1])
	assert.Equal(t, "CREATE INDEX ftx_items ON shop.items USING GIN (tenant_id, region, (to_tsvector('portuguese'::regconfig, coalesce(title, '')) || "+
		"to_tsvector('gofi_portuguese_prefix'::regconfig, coalesce(title, ''))))", up[2])

	spec.Concurrently = true
	concurrent := mustNew(t, "shop.items", spec)
	c1, _ := prefixed.Comment(pg)
	c2, _ := concurrent.Comment(pg)
	assert.Equal(t, c1, c2)
	files, err := fts.Migrations(pg, concurrent)
	require.NoError(t, err)
	require.Len(t, files, 3, "configuration and extension, then the concurrent index alone, then its comment")
	assert.Contains(t, files[0].Up, "CREATE EXTENSION IF NOT EXISTS btree_gin;\n")
	assert.Equal(t, "SELECT 1;\n", files[0].Down, "the shared extension and configuration are kept")
	assert.Equal(t, "CREATE INDEX CONCURRENTLY ftx_items ON shop.items USING GIN (tenant_id, region, (to_tsvector('portuguese'::regconfig, coalesce(title, '')) || "+
		"to_tsvector('gofi_portuguese_prefix'::regconfig, coalesce(title, ''))));\n", files[1].Up)
	assert.Equal(t, "COMMENT ON INDEX shop.ftx_items IS '"+c2+"';\n", files[2].Up)
}

func TestCodeColumns(t *testing.T) {
	pg := postgres.PostgresDialect{}
	spec := fts.Spec{
		Name:          "ftx_products_code",
		Columns:       []fts.Column{{Name: "sku", Weight: fts.A, Code: true}, {Name: "name", Weight: fts.B}},
		Language:      fts.Portuguese,
		Unaccent:      true,
		PrefixLexemes: true,
	}
	idx := mustNew(t, "products", spec)
	up, _, err := fts.Statements(pg, idx)
	require.NoError(t, err)
	pieces := "setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, " +
		"regexp_replace(regexp_replace(regexp_replace(coalesce(sku, ''), '[^[:alnum:]]+', ' ', 'g'), " +
		`'([[:alpha:]])([[:digit:]])', '\1 \2', 'g'), '([[:digit:]])([[:alpha:]])', '\1 \2', 'g')), 'A')`
	assert.Contains(t, up, "ALTER TABLE products ADD COLUMN ftx_products_code_tsv tsvector GENERATED ALWAYS AS ("+
		"setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(sku, '')), 'A') || "+
		"setweight(to_tsvector('gofi_portuguese_unaccent'::regconfig, coalesce(name, '')), 'B') || "+
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(sku, '')), 'A') || "+
		"setweight(to_tsvector('gofi_portuguese_prefix_unaccent'::regconfig, coalesce(name, '')), 'B') || "+
		pieces+") STORED", "only the Code column gets its pieces, read unstemmed, with its weight")

	plain := spec
	plain.Columns = []fts.Column{{Name: "sku", Weight: fts.A}, {Name: "name", Weight: fts.B}}
	c1, err := idx.Comment(pg)
	require.NoError(t, err)
	c2, err := mustNew(t, "products", plain).Comment(pg)
	require.NoError(t, err)
	assert.NotEqual(t, c1, c2, "Code is in the hash: an index built without the pieces is outdated")

	stemmed := mustNew(t, "products", fts.Spec{Name: "ftx_items", Columns: []fts.Column{{Name: "code", Code: true}},
		Strategy: fts.ExpressionIndex})
	up, _, err = fts.Statements(pg, stemmed)
	require.NoError(t, err)
	assert.Contains(t, up[0], "to_tsvector('simple'::regconfig, regexp_replace(", "without prefix lexemes the pieces read the index's configuration")

	_, _, err = fts.Statements(mysql.MySQLDialect{}, idx)
	assert.ErrorIs(t, err, mysql.ErrCodeColumn, "a FULLTEXT index holds the column as written")
	_, err = idx.Comment(mysql.MySQLDialect{})
	assert.ErrorIs(t, err, mysql.ErrCodeColumn)
}
