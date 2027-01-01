package fts_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver/postgres"
	"github.com/joaoprofile/gofi-sdk-go/sqln/fts"
)

// lexiconDB is a fake database of two tenants: it serves the indexed table
// and keeps the lexicon RefreshLexicon writes. Like a real one, it returns
// the entries of every scope to a query that does not ask for one.
type lexiconDB struct {
	table   [][]driver.Value // the scope columns and the document
	lexicon [][]driver.Value // the inserted rows; the scope, when kept, is first
	columns []string
	old     bool // the lexicon table has no scope column
}

type undefinedColumn struct{}

func (undefinedColumn) Error() string    { return `ERROR: column "scope" does not exist (SQLSTATE 42703)` }
func (undefinedColumn) SQLState() string { return "42703" }

func (l *lexiconDB) open(t *testing.T) *sql.DB {
	db := sql.OpenDB(l)
	t.Cleanup(func() { db.Close() })
	return db
}

func (l *lexiconDB) Connect(context.Context) (driver.Conn, error) { return lexiconConn{l}, nil }
func (l *lexiconDB) Driver() driver.Driver                        { return catalogDriver{} }

type lexiconConn struct{ l *lexiconDB }

func (c lexiconConn) Prepare(q string) (driver.Stmt, error) { return lexiconStmt{c.l, q}, nil }
func (lexiconConn) Close() error                            { return nil }
func (lexiconConn) Begin() (driver.Tx, error)               { return lexiconTx{}, nil }

func readsScope(q string) bool {
	return strings.Contains(q, "(scope,") || strings.Contains(q, "scope = ")
}

type lexiconTx struct{}

func (lexiconTx) Commit() error   { return nil }
func (lexiconTx) Rollback() error { return nil }

type lexiconStmt struct {
	l *lexiconDB
	q string
}

func (lexiconStmt) Close() error  { return nil }
func (lexiconStmt) NumInput() int { return -1 }

func (s lexiconStmt) Exec(args []driver.Value) (driver.Result, error) {
	if s.l.old && readsScope(s.q) {
		return nil, undefinedColumn{}
	}
	if rest, ok := strings.CutPrefix(s.q, "INSERT INTO ftx_scoped_lex ("); ok {
		names, _, _ := strings.Cut(rest, ")")
		s.l.columns = strings.Split(names, ", ")
		s.l.lexicon = slices.Collect(slices.Chunk(args, len(s.l.columns)))
	}
	return driver.RowsAffected(0), nil
}

func (s lexiconStmt) Query(args []driver.Value) (driver.Rows, error) {
	if s.l.old && readsScope(s.q) {
		return nil, undefinedColumn{}
	}
	if strings.Contains(s.q, "FROM products") {
		return &tableRows{rows: s.l.table, width: strings.Count(s.q, ",") + 1}, nil
	}
	col := func(row []driver.Value, name string) driver.Value { return row[slices.Index(s.l.columns, name)] }
	var out [][]driver.Value
	for _, row := range s.l.lexicon {
		if strings.Contains(s.q, "scope = ") && !slices.Contains(args, col(row, "scope")) {
			continue
		}
		if strings.HasPrefix(s.q, "SELECT term ") {
			if slices.Contains(args, col(row, "term")) {
				out = append(out, []driver.Value{col(row, "term")})
			}
			continue
		}
		out = append(out, []driver.Value{col(row, "word"), col(row, "term"), col(row, "ndoc")})
	}
	width := 3
	if strings.HasPrefix(s.q, "SELECT term ") {
		width = 1
	}
	return &tableRows{rows: out, width: width}, nil
}

type tableRows struct {
	rows  [][]driver.Value
	width int
}

func (r *tableRows) Columns() []string { return make([]string, r.width) }
func (*tableRows) Close() error        { return nil }
func (r *tableRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// The lexicon of a scoped index keeps the words of each tenant apart. It used
// to mix them: a typo in one tenant suggested a word only another one has.
func TestSuggestStaysInTheScope(t *testing.T) {
	pg := postgres.PostgresDialect{}
	idx := mustNew(t, "products", fts.Spec{Name: "ftx_scoped", Columns: []fts.Column{{Name: "name"}}, Suggest: true, Scope: []string{"tenant_id", "region"}})
	l := &lexiconDB{table: [][]driver.Value{
		{"1", "south", "Projeto Andromeda"},
		{"2", "south", "Mouse"},
		{"2", "north", "Teclado"},
		{nil, "south", "Andromedas"}, // matches no equality filter
	}}
	db := l.open(t)
	n, err := fts.RefreshLexicon(t.Context(), db, pg, idx)
	require.NoError(t, err)
	assert.Equal(t, 4, n)

	_, _, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada"))
	assert.ErrorIs(t, err, fts.ErrScopeRequired)
	_, _, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(1))
	assert.ErrorIs(t, err, fts.ErrScopeRequired, "every scope column needs a value")
	_, _, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(nil, "south"))
	assert.ErrorIs(t, err, fts.ErrScopeRequired)
	_, _, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(1.5, "south"))
	assert.ErrorIs(t, err, fts.ErrScopeRequired, "a float has no single text form")

	got, changed, err := fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(int32(1), "south"))
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, "andromeda", got.Term())
	for _, other := range [][]any{{2, "south"}, {2, "north"}, {1, "north"}, {"", "south"}, {`1","south`, ""}} {
		got, changed, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(other...))
		require.NoError(t, err)
		assert.False(t, changed, "scope %v got %q, a word of another tenant", other, got.Term())
	}
}

// A lexicon created before it was scoped is refused, never read.
func TestSuggestRefusesAnUnscopedLexicon(t *testing.T) {
	pg := postgres.PostgresDialect{}
	idx := mustNew(t, "products", fts.Spec{Name: "ftx_scoped", Columns: []fts.Column{{Name: "name"}}, Suggest: true, Scope: []string{"tenant_id"}})
	db := (&lexiconDB{old: true, table: [][]driver.Value{{"1", "Andromeda"}}}).open(t)
	_, err := fts.RefreshLexicon(t.Context(), db, pg, idx)
	assert.ErrorIs(t, err, fts.ErrIndexOutdated)
	_, _, err = fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(1))
	assert.ErrorIs(t, err, fts.ErrIndexOutdated)
	assert.ErrorContains(t, err, "migration")
	assert.True(t, errors.As(err, new(undefinedColumn)), "the cause is kept")
}

func TestScopedLexiconDDL(t *testing.T) {
	pg := postgres.PostgresDialect{}
	spec := fts.Spec{Name: "ftx_scoped", Columns: []fts.Column{{Name: "name"}}, Suggest: true, Scope: []string{"tenant_id"}}
	idx := mustNew(t, "products", spec)
	up, down, err := fts.Statements(pg, idx)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		"CREATE TABLE ftx_scoped_lex (scope text NOT NULL, term text NOT NULL, word text NOT NULL, ndoc integer NOT NULL, PRIMARY KEY (scope, term))",
		"CREATE INDEX ftx_scoped_lexg ON ftx_scoped_lex USING GIN (scope, term gin_trgm_ops)",
	}, up[len(up)-3:])
	assert.Contains(t, down, "DROP TABLE IF EXISTS ftx_scoped_lex")
	checks := pg.TextChecks(idx.Definition())
	require.Len(t, checks, 1)
	assert.Contains(t, checks[0].Query, "attname = 'scope'")
}

// Values compare as PostgreSQL writes them as text.
func TestSearchScopeValues(t *testing.T) {
	id := uuid.MustParse("6F9619FF-8B86-D011-B42D-00CF4FC964FF")
	pg := postgres.PostgresDialect{}
	idx := mustNew(t, "products", fts.Spec{Name: "ftx_scoped", Columns: []fts.Column{{Name: "name"}}, Suggest: true, Scope: []string{"tenant_id"}})
	type tenant string
	for text, v := range map[string]any{
		"6f9619ff-8b86-d011-b42d-00cf4fc964ff": id, "42": uint8(42), "true": true, "acme": tenant("acme"), "7": new(int64(7)),
	} {
		l := &lexiconDB{table: [][]driver.Value{{text, "Andromeda"}}}
		db := l.open(t)
		_, err := fts.RefreshLexicon(t.Context(), db, pg, idx)
		require.NoError(t, err)
		_, changed, err := fts.Suggest(t.Context(), db, pg, idx.Search("andromada").Scope(v))
		require.NoError(t, err)
		assert.True(t, changed, "%T %v", v, v)
	}
}
