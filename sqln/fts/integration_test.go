package fts_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/joaoprofile/gofi-sdk-go/sqln"
	"github.com/joaoprofile/gofi-sdk-go/sqln/connection"
	"github.com/joaoprofile/gofi-sdk-go/sqln/criteria"
	_ "github.com/joaoprofile/gofi-sdk-go/sqln/driver/mysql"
	_ "github.com/joaoprofile/gofi-sdk-go/sqln/driver/postgres"
	"github.com/joaoprofile/gofi-sdk-go/sqln/filter"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
	"github.com/joaoprofile/gofi-sdk-go/sqln/migrate"
	"github.com/joaoprofile/gofi-sdk-go/sqln/pagination"
)

// Set GOFI_IT_POSTGRES_DSN (eval "$(.github/scripts/it-postgres.sh)") to run it.
func TestIntegration_PostgresFullText(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	fullTextScenario(t, connection.DriverPostgres, dsn,
		`CREATE TABLE it_fts_products (id bigint PRIMARY KEY, name text, description text)`)
}

// Set GOFI_IT_MYSQL_DSN (e.g. root:pw@tcp(localhost:3306)/it) to run it.
func TestIntegration_MySQLFullText(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_MYSQL_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_MYSQL_DSN not set")
	}
	fullTextScenario(t, connection.DriverMySQL, dsn,
		`CREATE TABLE it_fts_products (id bigint PRIMARY KEY, name varchar(200), description text)
		 DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_0900_ai_ci`)
}

type itProduct struct {
	ID int64 `db:"id"`
}

var itIndex = fts.MustIndex("it_fts_products", fts.Spec{
	Name:     "ftx_it_fts_products",
	Columns:  []fts.Column{{Name: "name", Weight: fts.A}, {Name: "description", Weight: fts.B}},
	Language: fts.Portuguese,
	Unaccent: true,
	Synonyms: [][]string{{"notebook", "laptop"}},
	Suggest:  true,
})

func fullTextScenario(t *testing.T, driver connection.DriverName, dsn, createTable string) {
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: driver, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()

	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			_, err := db.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	exec("DROP TABLE IF EXISTS it_fts_products", "DROP TABLE IF EXISTS ftx_it_fts_products_lex", createTable)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_products")
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS ftx_it_fts_products_lex")
	})
	exec(`INSERT INTO it_fts_products (id, name, description) VALUES
		(1, 'Cafeteira Elétrica', 'máquina de café expresso'),
		(2, 'Notebook Gamer', 'placa de vídeo dedicada'),
		(3, 'Café em grãos', 'café especial torrado'),
		(4, 'Mouse sem fio', 'para notebook e desktop')`)

	search := func(s fts.Search) ([]int64, error) {
		rows, err := sqln.FindFromCriteria[itProduct](ctx,
			criteria.From("it_fts_products", "p").Select("p.id").Where(criteria.Match(s)).OrderBy(criteria.Asc("p.id")),
		).WithConnection(conn).List()
		ids := make([]int64, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		return ids, err
	}

	// No index: the search does not run, the connection says why.
	_, err = search(itIndex.Search("cafe"))
	require.ErrorIs(t, err, fts.ErrIndexMissing)

	up, down, err := fts.Statements(d, itIndex)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, itIndex))

	for _, tt := range []struct {
		name string
		s    fts.Search
		want []int64
	}{
		{"word, accent-insensitive", itIndex.Search("cafe"), []int64{1, 3}},
		{"accented query", itIndex.Search("ELÉTRICA"), []int64{1}},
		{"exclusion", itIndex.Search("notebook -mouse"), []int64{2}},
		{"alternatives", itIndex.Search("cafe OR mouse"), []int64{1, 3, 4}},
		{"phrase with a stopword", itIndex.Search(`"maquina de cafe"`), []int64{1}},
		{"phrase out of order", itIndex.Search(`"cafe maquina"`), []int64{}},
		{"prefix", itIndex.Search("note gam").Mode(fts.Prefix), []int64{2}},
		{"any term", itIndex.Search("torrado dedicada").Mode(fts.AnyTerm), []int64{2, 3}},
		{"short words dropped on MySQL, ignored on PostgreSQL", itIndex.Search("de notebook e"), []int64{2, 4}},
		{"synonym", itIndex.Search("laptop"), []int64{2, 4}},
		{"excluded synonym", itIndex.Search("gamer -laptop"), []int64{}},
		// máquina(1) de(2) café(3) expresso(4): 3 positions apart, in any order.
		{"near enough", itIndex.Search(`"expresso maquina"~3`), []int64{1}},
		{"too far", itIndex.Search(`"maquina expresso"~2`), []int64{}},
		{"adjacent", itIndex.Search(`"cafe expresso"~1`), []int64{1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ids, err := search(tt.s)
			require.NoError(t, err)
			assert.Equal(t, tt.want, append([]int64{}, ids...))
		})
	}

	// Ranked and paged: the relevance alias is a sort column.
	s := itIndex.Search("cafe")
	page, err := sqln.FindFromCriteria[itProduct](ctx,
		criteria.From("it_fts_products", "p").Select("p.id").SelectRelevance(s, "relevance").Where(criteria.Match(s)),
	).WithConnection(conn).WithPage(pagination.NewPageRequest(0, 1, []pagination.Sort{pagination.NewSort("relevance", pagination.DESC)})).PagedList()
	require.NoError(t, err)
	assert.EqualValues(t, 2, page.TotalElements)
	assert.Equal(t, []itProduct{{ID: 3}}, page.Content, "café in the name and twice in the description ranks first")

	// Terms in different weighted columns still rank: "cafe" is in the
	// description of 1, "eletrica" in its name.
	type scored struct {
		ID        int64   `db:"id"`
		Relevance float64 `db:"relevance"`
	}
	both := itIndex.Search("cafe eletrica")
	hits, err := sqln.FindFromCriteria[scored](ctx,
		criteria.From("it_fts_products", "p").Select("p.id").SelectRelevance(both, "relevance").Where(criteria.Match(both)),
	).WithConnection(conn).List()
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Positive(t, hits[0].Relevance)

	// Highlight: the same marked words on both databases, scanned into
	// fts.Highlight and escaped by HTML.
	type snippet struct {
		ID      int64         `db:"id"`
		Snippet fts.Highlight `db:"snippet"`
	}
	highlight := func(s fts.Search, column string) map[int64]string {
		t.Helper()
		rows, err := sqln.FindFromCriteria[snippet](ctx,
			criteria.From("it_fts_products", "p").Select("p.id").SelectHighlight(s, column, "snippet").
				Where(criteria.Match(s)).OrderBy(criteria.Asc("p.id")),
		).WithConnection(conn).List()
		require.NoError(t, err)
		out := map[int64]string{}
		for _, r := range rows {
			out[r.ID] = r.Snippet.HTML()
		}
		return out
	}
	assert.Equal(t, map[int64]string{1: "Cafeteira Elétrica", 3: "<mark>Café</mark> em grãos"},
		highlight(itIndex.Search("cafe"), "name"), "whole words: cafeteira is another word")
	assert.Equal(t, map[int64]string{3: "<mark>café</mark> especial <mark>torrado</mark>"},
		highlight(itIndex.Search("cafe torrado"), "description"))
	assert.Equal(t, map[int64]string{2: "<mark>Notebook</mark> Gamer", 4: "Mouse sem fio"},
		highlight(itIndex.Search("note").Mode(fts.Prefix), "name"))
	assert.Equal(t, map[int64]string{2: "<mark>Notebook</mark> Gamer", 4: "Mouse sem fio"},
		highlight(itIndex.Search("laptop"), "name"), "synonyms are marked")

	// Did you mean: the same correction on both databases.
	n, err := fts.RefreshLexicon(ctx, db, d, itIndex)
	require.NoError(t, err)
	assert.Positive(t, n)
	for term, want := range map[string]string{
		"cafeteria eletrica": "cafeteira eletrica",
		"notbook -mause":     "notebook -mause", // negated words are not corrected
		`"mause" gamer`:      `"mouse" gamer`,
	} {
		got, changed, err := fts.Suggest(ctx, db, d, itIndex.Search(term))
		require.NoError(t, err, term)
		assert.True(t, changed, term)
		assert.Equal(t, want, got.Term(), term)
	}
	for _, term := range []string{"cafe", "elétrica", "xyzzyqw", "de"} {
		got, changed, err := fts.Suggest(ctx, db, d, itIndex.Search(term))
		require.NoError(t, err, term)
		assert.False(t, changed, term)
		assert.Equal(t, term, got.Term())
	}
	fixed, _, err := fts.Suggest(ctx, db, d, itIndex.Search("cafeteria"))
	require.NoError(t, err)
	ids, err := search(fixed)
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, ids, "the corrected search finds what the typo missed")

	// The plan reads the index.
	query, args, err := criteria.From("it_fts_products", "p").Select("p.id").
		Where(criteria.Match(s)).OrderBy(criteria.ByRelevance(s)).Build(d)
	require.NoError(t, err)
	assert.Contains(t, explain(t, db, driver, query, args), "ftx_it_fts_products")

	// A changed definition is detected, never silently searched.
	changed, err := fts.NewIndex("it_fts_products", fts.Spec{Name: "ftx_it_fts_products", Columns: []fts.Column{{Name: "name"}}})
	require.NoError(t, err)
	assert.ErrorIs(t, fts.Check(ctx, db, d, changed), fts.ErrIndexOutdated)

	// Down drops it; Create (the Ensure policy) brings it back.
	exec(down...)
	assert.ErrorIs(t, fts.Check(ctx, db, d, itIndex), fts.ErrIndexMissing)
	require.NoError(t, fts.Create(ctx, db, d, itIndex))
	ids, err = search(itIndex.Search("cafe"))
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 3}, ids)
}

// explain returns the plan of query; PostgreSQL is kept off sequential scans,
// which win on a four-row table.
func explain(t *testing.T, db *sql.DB, driver connection.DriverName, query string, args []any) string {
	ctx := context.Background()
	c, err := db.Conn(ctx)
	require.NoError(t, err)
	defer c.Close()
	if driver == connection.DriverPostgres {
		_, err = c.ExecContext(ctx, "SET enable_seqscan = off")
		require.NoError(t, err)
		defer c.ExecContext(ctx, "RESET enable_seqscan")
	}
	rows, err := c.QueryContext(ctx, "EXPLAIN "+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	cols, _ := rows.Columns()
	var plan []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		for _, v := range vals {
			plan = append(plan, v.String)
		}
	}
	require.NoError(t, rows.Err())
	return strings.Join(plan, " ")
}

func TestIntegration_PostgresBootMigratesAndChecks(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	bootScenario(t, connection.DriverPostgres, dsn, `CREATE TABLE it_fts_boot (id bigint PRIMARY KEY, name text)`,
		fts.Spec{Name: "ftx_it_fts_boot", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese})
}

// CREATE INDEX CONCURRENTLY cannot run inside a transaction block: it must
// reach golang-migrate in a file of its own.
func TestIntegration_PostgresConcurrentMigration(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	bootScenario(t, connection.DriverPostgres, dsn, `CREATE TABLE it_fts_boot (id bigint PRIMARY KEY, name text)`,
		fts.Spec{Name: "ftx_it_fts_boot", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese,
			Unaccent: true, Strategy: fts.ExpressionIndex, Concurrently: true})
}

func TestIntegration_MySQLBootMigratesAndChecks(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_MYSQL_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_MYSQL_DSN not set")
	}
	bootScenario(t, connection.DriverMySQL, dsn,
		`CREATE TABLE it_fts_boot (id bigint PRIMARY KEY, name varchar(200), notes text) DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_0900_ai_ci`,
		fts.Spec{Name: "ftx_it_fts_boot", Columns: []fts.Column{{Name: "name", Weight: fts.A}, {Name: "notes", Weight: fts.C}},
			Language: fts.Portuguese, Unaccent: true})
}

// Unaccent on MySQL needs an accent-insensitive collation: the index works,
// but "cafe" would not find "café", so the check refuses it.
func TestIntegration_MySQLAccentSensitiveCollation(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_MYSQL_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_MYSQL_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverMySQL, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_cs")
	_, err = db.ExecContext(ctx, "CREATE TABLE it_fts_cs (id int PRIMARY KEY, name varchar(100)) DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_0900_as_cs")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_cs") })

	idx, err := fts.NewIndex("it_fts_cs", fts.Spec{Name: "ftx_it_fts_cs", Columns: []fts.Column{{Name: "name"}}, Unaccent: true})
	require.NoError(t, err)
	err = fts.Create(ctx, db, d, idx)
	assert.ErrorIs(t, err, fts.ErrServerConfig)
	assert.ErrorContains(t, err, "collation of name is utf8mb4_0900_as_cs")
}

// bootScenario opens a connection the way gofi's database component does:
// migrations first (a multi-statement file, then the index rendered by
// WriteMigration), then the startup check of the declared index.
func bootScenario(t *testing.T, driver connection.DriverName, dsn, createTable string, spec fts.Spec) {
	ctx := context.Background()
	d, ok := connection.GetDriver(driver)
	require.True(t, ok)
	idx, err := fts.NewIndex("it_fts_boot", spec)
	require.NoError(t, err)

	reset := func() {
		raw, err := d.Open(connection.Config{DSN: dsn})
		require.NoError(t, err)
		defer raw.Close()
		for _, s := range []string{"DROP TABLE IF EXISTS it_fts_boot", "DROP TABLE IF EXISTS schema_migrations"} {
			_, err := raw.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	reset()
	t.Cleanup(reset)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/000001_boot_table.up.sql",
		[]byte(createTable+";\nINSERT INTO it_fts_boot (id, name) VALUES (1, 'Café Expresso'), (2, 'Chá Verde');\n"), 0o600))
	require.NoError(t, os.WriteFile(dir+"/000001_boot_table.down.sql", []byte("DROP TABLE it_fts_boot;\n"), 0o600))
	require.NoError(t, fts.WriteMigration(dir, 2, "boot_search", d.Dialect(), idx))

	cfg := connection.Config{Driver: driver, DSN: dsn, FullText: connection.FullTextConfig{Indexes: []*fts.Index{idx}}}
	_, err = connection.NewConnection(cfg)
	require.ErrorIs(t, err, fts.ErrIndexMissing, "without migrations the startup fails")

	conn, err := connection.NewConnection(cfg, connection.WithMigrations(migrate.Config{Path: dir}))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	rows, err := sqln.FindFromCriteria[itProduct](ctx,
		criteria.From("it_fts_boot", "b").Select("b.id").Where(criteria.Match(idx.Search("cafe"))),
	).WithConnection(conn).List()
	require.NoError(t, err)
	assert.Equal(t, []itProduct{{ID: 1}}, rows)
}

// PrefixLexemes: a prefix matches the words as written, never a stem that
// is shorter than the typed text ("camis" is stemmed to 'cam', the stem of
// "Cama"); whole words, and Auto's long words, still match through the stems.
func TestIntegration_PostgresPrefixLexemes(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverPostgres, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()
	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			_, err := db.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	exec("DROP TABLE IF EXISTS it_fts_typed", `CREATE TABLE it_fts_typed (id bigint PRIMARY KEY, name text, sku text)`)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_typed") })
	exec(`INSERT INTO it_fts_typed (id, name, sku) VALUES
		(1, 'Camisetas Azul', 'CAM-001'),
		(2, 'Camomila', 'CHA-10'),
		(3, 'Cama Box', 'AB-12/3'),
		(4, 'Camiseta Polo', NULL),
		(5, 'Tênis Esportivo', 'TN-9'),
		(6, 'Polo Verde', 'CAMIS'),
		(7, 'Cama Azul', NULL),
		(8, 'Bolsa Couro', 'BL-1')`)

	idx, err := fts.NewIndex("it_fts_typed", fts.Spec{
		Name:          "ftx_it_fts_typed",
		Columns:       []fts.Column{{Name: "name", Weight: fts.A}, {Name: "sku", Weight: fts.A}},
		Language:      fts.Portuguese,
		Unaccent:      true,
		PrefixLexemes: true,
	})
	require.NoError(t, err)
	up, down, err := fts.Statements(d, idx)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, idx))

	search := func(s fts.Search) []int64 {
		t.Helper()
		rows, err := sqln.FindFromCriteria[itProduct](ctx,
			criteria.From("it_fts_typed", "p").Select("p.id").Where(criteria.Match(s)).OrderBy(criteria.Asc("p.id")),
		).WithConnection(conn).List()
		require.NoError(t, err)
		ids := []int64{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	for _, tt := range []struct {
		name, term string
		mode       fts.Mode
		want       []int64
	}{
		{"a prefix is not stemmed", "camis", fts.Auto, []int64{1, 4, 6}},
		{"Prefix mode too", "camis", fts.Prefix, []int64{1, 4, 6}},
		{"a short prefix", "cam", fts.Auto, []int64{1, 2, 3, 4, 6, 7}},
		{"every word a prefix of the words as written", "camis azu", fts.Auto, []int64{1}},
		{"a long word also matches its stem: plural finds singular", "camisetas", fts.Auto, []int64{1, 4}},
		{"whole words match their stems", "camisetas", fts.Websearch, []int64{1, 4}},
		{"long and short words", "camisetas pol", fts.Auto, []int64{4}},
		{"plural finds singular", "bolsas", fts.Auto, []int64{8}},
		{"accents folded", "tenis", fts.Auto, []int64{5}},
		{"accented prefix", "TÊN", fts.Auto, []int64{5}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, search(idx.Search(tt.term).Mode(tt.mode)))
		})
	}

	// The dynamic filter: an equality hit on the code first, then relevance,
	// then the page's sort; the count binds the same parameters.
	m := filter.Mapping{
		"q":  {Search: idx, SearchOn: "p", SearchMode: fts.Auto, SearchExact: []string{"p.sku"}},
		"id": {Column: "p.id", Sortable: true},
	}
	page := func(sortField, direction string) *sqln.Page[itProduct] {
		t.Helper()
		fs := filter.NewFilters().Add(filter.NewFilter("q", filter.Search, "camis"))
		fs.Params.SortField, fs.Params.SortDirection = sortField, direction
		qp, err := filter.Build("SELECT p.id FROM it_fts_typed p WHERE 1=1", nil, fs, m, d)
		require.NoError(t, err)
		pr, err := sqln.NewPageRequestFilter(fs, m)
		require.NoError(t, err)
		p, err := sqln.FindWithFilter[itProduct](ctx, qp).WithConnection(conn).WithPage(pr).PagedList()
		require.NoError(t, err)
		return p
	}
	for _, sortField := range []string{"", filter.Relevance} {
		p := page(sortField, "ASC")
		assert.EqualValues(t, 3, p.TotalElements)
		assert.Equal(t, []itProduct{{ID: 6}, {ID: 1}, {ID: 4}}, p.Content, "sort field %q", sortField)
	}
	assert.Equal(t, []itProduct{{ID: 1}, {ID: 4}, {ID: 6}}, page("id", "ASC").Content, "a chosen sort has no relevance")

	// The combined query reads the index.
	qp, err := filter.Build("SELECT p.id FROM it_fts_typed p WHERE 1=1", nil,
		filter.NewFilters().Add(filter.NewFilter("q", filter.Search, "camisetas azu")), m, d)
	require.NoError(t, err)
	assert.Contains(t, explain(t, db, connection.DriverPostgres, qp.Query+" ORDER BY "+strings.Join(qp.Order, ", "), qp.Params), "ftx_it_fts_typed")

	exec(down...)
}

// Code: a later piece of an identifier finds it — the part after a hyphen,
// the number without its letter prefix, the code as a marketplace link writes
// it — which the parser alone reads as -9126 or mlb5653939847.
func TestIntegration_PostgresCodePieces(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverPostgres, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()
	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			_, err := db.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	exec("DROP TABLE IF EXISTS it_fts_code", `CREATE TABLE it_fts_code (id bigint PRIMARY KEY, name text, sku text, code text)`)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_code") })
	exec(`INSERT INTO it_fts_code (id, name, sku, code) VALUES
		(1, 'Tênis Fila', 'VE901-9126', 'MLB5653939847'),
		(2, 'Camiseta Polo', 'AB.12/34CD', 'MLB8101632484'),
		(3, 'Kit 9126 peças', 'X1', 'B0C1234567')`)

	idx, err := fts.NewIndex("it_fts_code", fts.Spec{
		Name: "ftx_it_fts_code",
		Columns: []fts.Column{
			{Name: "code", Weight: fts.A, Code: true}, {Name: "sku", Weight: fts.A, Code: true}, {Name: "name", Weight: fts.B},
		},
		Language:      fts.Portuguese,
		Unaccent:      true,
		PrefixLexemes: true,
	})
	require.NoError(t, err)
	up, down, err := fts.Statements(d, idx)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, idx))

	search := func(term string) []int64 {
		t.Helper()
		rows, err := sqln.FindFromCriteria[itProduct](ctx,
			criteria.From("it_fts_code", "p").Select("p.id").Where(criteria.Match(idx.Search(term).Mode(fts.Auto))).OrderBy(criteria.Asc("p.id")),
		).WithConnection(conn).List()
		require.NoError(t, err)
		ids := []int64{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	for _, tt := range []struct {
		name, term string
		want       []int64
	}{
		{"the part after a hyphen", "9126", []int64{1, 3}},
		{"a middle piece", "901", []int64{1}},
		{"the start, as before", "ve9", []int64{1}},
		{"the whole code", "VE901-9126", []int64{1}},
		{"the number without its prefix", "5653939847", []int64{1}},
		{"a prefix of that number", "565393", []int64{1}},
		{"the code as a link writes it", "MLB-5653939847", []int64{1}},
		{"the code as stored", "mlb5653939847", []int64{1}},
		{"letters after digits", "cd", []int64{2}},
		{"pieces of another code", "ab 34", []int64{2}},
		{"an ASIN-like code", "1234567", []int64{3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, search(tt.term))
		})
	}
	exec(down...)
}

// Scope: GIN (tenant_id, document) through btree_gin. A search filtered by
// the tenant reads that tenant's entries in the index; an index built
// without the scope is outdated for the scoped definition, and back.
func TestIntegration_PostgresScope(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverPostgres, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()
	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			_, err := db.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	exec("DROP TABLE IF EXISTS it_fts_scoped", `CREATE TABLE it_fts_scoped (id bigint PRIMARY KEY, tenant_id bigint NOT NULL, name text)`)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_fts_scoped") })
	exec(`INSERT INTO it_fts_scoped (id, tenant_id, name) VALUES
		(1, 1, 'Camiseta Azul'),
		(2, 1, 'Café Expresso'),
		(3, 2, 'Camiseta Verde'),
		(4, 2, 'Cama Box'),
		(5, 1, 'Camisa Polo')`)

	spec := fts.Spec{
		Name:          "ftx_it_fts_scoped",
		Columns:       []fts.Column{{Name: "name", Weight: fts.A}},
		Language:      fts.Portuguese,
		Unaccent:      true,
		PrefixLexemes: true,
		Scope:         []string{"tenant_id"},
	}
	idx, err := fts.NewIndex("it_fts_scoped", spec)
	require.NoError(t, err)
	spec.Scope = nil
	unscoped, err := fts.NewIndex("it_fts_scoped", spec)
	require.NoError(t, err)

	up, down, err := fts.Statements(d, unscoped)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, unscoped))
	assert.ErrorIs(t, fts.Check(ctx, db, d, idx), fts.ErrIndexOutdated, "an index built without the scope")
	exec(down...)

	up, down, err = fts.Statements(d, idx)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, idx), "a GIN index of several columns is found")
	assert.ErrorIs(t, fts.Check(ctx, db, d, unscoped), fts.ErrIndexOutdated)

	byTenant := func(tenant int64, s fts.Search) *criteria.Query {
		return criteria.From("it_fts_scoped", "p").Select("p.id").
			Where(criteria.Eq("p.tenant_id", tenant), criteria.Match(s))
	}
	search := func(tenant int64, s fts.Search) []int64 {
		t.Helper()
		rows, err := sqln.FindFromCriteria[itProduct](ctx, byTenant(tenant, s).OrderBy(criteria.Asc("p.id"))).WithConnection(conn).List()
		require.NoError(t, err)
		ids := []int64{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	assert.Equal(t, []int64{1, 5}, search(1, idx.Search("cami").Mode(fts.Auto)))
	assert.Equal(t, []int64{3}, search(2, idx.Search("camis").Mode(fts.Auto)))
	assert.Equal(t, []int64{2}, search(1, idx.Search("cafe")))
	assert.Equal(t, []int64{}, search(2, idx.Search("cafe")))

	query, args, err := byTenant(1, idx.Search("camis").Mode(fts.Auto)).Build(d)
	require.NoError(t, err)
	plan := explain(t, db, connection.DriverPostgres, query, args)
	assert.Contains(t, plan, "Bitmap Index Scan on ftx_it_fts_scoped")
	assert.Regexp(t, `Index Cond: \(\(tenant_id = .+\) AND \(ftx_it_fts_scoped_tsv @@ `, plan, "the tenant and the match are both read from the index")

	exec(down...)
	assert.ErrorIs(t, fts.Check(ctx, db, d, idx), fts.ErrIndexMissing)
}

// Suggestions on a scoped index read the words of one tenant only, and a
// lexicon created before it was scoped is refused.
func TestIntegration_PostgresScopedSuggest(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverPostgres, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db, d := conn.DB(), conn.Dialect()
	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			_, err := db.ExecContext(ctx, s)
			require.NoError(t, err, s)
		}
	}
	drop := []string{"DROP TABLE IF EXISTS it_fts_suggest", "DROP TABLE IF EXISTS ftx_it_fts_suggest_lex"}
	exec(drop...)
	t.Cleanup(func() {
		for _, s := range drop {
			_, _ = db.ExecContext(ctx, s)
		}
	})
	exec("CREATE TABLE it_fts_suggest (id bigint PRIMARY KEY, tenant_id uuid, region bigint NOT NULL, name text)",
		`INSERT INTO it_fts_suggest (id, tenant_id, region, name) VALUES
		(1, '6f9619ff-8b86-d011-b42d-00cf4fc964ff', 1, 'Projeto Andromeda'),
		(2, '11111111-1111-1111-1111-111111111111', 1, 'Mouse sem fio'),
		(3, NULL, 1, 'Andromedas')`)
	idx, err := fts.NewIndex("it_fts_suggest", fts.Spec{
		Name: "ftx_it_fts_suggest", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese,
		Suggest: true, Scope: []string{"tenant_id", "region"},
	})
	require.NoError(t, err)
	up, down, err := fts.Statements(d, idx)
	require.NoError(t, err)
	exec(up...)
	require.NoError(t, fts.Check(ctx, db, d, idx))
	n, err := fts.RefreshLexicon(ctx, db, d, idx)
	require.NoError(t, err)
	assert.Equal(t, 5, n)

	suggest := func(tenant string) (string, bool) {
		t.Helper()
		got, changed, err := fts.Suggest(ctx, db, d, idx.Search("andromada").Scope(uuid.MustParse(tenant), 1))
		require.NoError(t, err)
		return got.Term(), changed
	}
	term, changed := suggest("6f9619ff-8b86-d011-b42d-00cf4fc964ff")
	assert.True(t, changed)
	assert.Equal(t, "andromeda", term)
	_, changed = suggest("11111111-1111-1111-1111-111111111111")
	assert.False(t, changed, "a word of another tenant")
	_, _, err = fts.Suggest(ctx, db, d, idx.Search("andromada"))
	assert.ErrorIs(t, err, fts.ErrScopeRequired)

	// The lexicon as older versions created it.
	exec("DROP TABLE ftx_it_fts_suggest_lex", "CREATE TABLE ftx_it_fts_suggest_lex (term text PRIMARY KEY, word text NOT NULL, ndoc integer NOT NULL)")
	assert.ErrorIs(t, fts.Check(ctx, db, d, idx), fts.ErrIndexMissing)
	_, _, err = fts.Suggest(ctx, db, d, idx.Search("andromada").Scope(uuid.MustParse("6f9619ff-8b86-d011-b42d-00cf4fc964ff"), 1))
	assert.ErrorIs(t, err, fts.ErrIndexOutdated)
	_, err = fts.RefreshLexicon(ctx, db, d, idx)
	assert.ErrorIs(t, err, fts.ErrIndexOutdated)
	exec(down...)
}

// Scope on an ExpressionIndex built CONCURRENTLY, through the migrations:
// btree_gin is created in the first file, the index alone in the next one.
func TestIntegration_PostgresScopeConcurrentMigration(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	bootScenario(t, connection.DriverPostgres, dsn,
		`CREATE TABLE it_fts_boot (id bigint PRIMARY KEY, tenant_id bigint NOT NULL DEFAULT 1, name text)`,
		fts.Spec{Name: "ftx_it_fts_boot", Columns: []fts.Column{{Name: "name"}}, Language: fts.Portuguese,
			Unaccent: true, Strategy: fts.ExpressionIndex, Concurrently: true, Scope: []string{"tenant_id"}})
}
