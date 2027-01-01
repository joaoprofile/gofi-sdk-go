package mapping

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type person struct {
	ID   int64  `db:"id"`
	Name string `db:"name"`
	City string `db:"city"`
}

func TestGetContentList_MapsByColumnName(t *testing.T) {
	rows := rowsFromValues(t, []string{"city", "id", "name"}, [][]driver.Value{{"Recife", int64(7), "Ana"}})
	list, err := GetContentList[person](rows)
	require.NoError(t, err)
	assert.Equal(t, []person{{ID: 7, Name: "Ana", City: "Recife"}}, list)
}

func TestGetContentList_IgnoresExtraColumns(t *testing.T) {
	// Oracle pagination wraps the query and adds an rn column.
	rows := rowsFromValues(t, []string{"ID", "NAME", "CITY", "RN"}, [][]driver.Value{{int64(1), "Bia", "Natal", int64(1)}})
	list, err := GetContentList[person](rows)
	require.NoError(t, err)
	assert.Equal(t, []person{{ID: 1, Name: "Bia", City: "Natal"}}, list)
}

func TestGetContentList_AliasedColumnsStayPositional(t *testing.T) {
	// Legacy queries whose aliases differ from the db tags keep positional mapping.
	rows := rowsFromValues(t, []string{"person_id", "full_name", "town"}, [][]driver.Value{{int64(3), "Caio", "Olinda"}})
	list, err := GetContentList[person](rows)
	require.NoError(t, err)
	assert.Equal(t, []person{{ID: 3, Name: "Caio", City: "Olinda"}}, list)
}

type withTwoIDs struct {
	ID    int64 `db:"id"`
	Owner struct {
		ID int64 `db:"id"`
	} `db:"owner"`
}

func TestGetContentList_AmbiguousTagsStayPositional(t *testing.T) {
	rows := rowsFromValues(t, []string{"id", "id"}, [][]driver.Value{{int64(1), int64(2)}})
	list, err := GetContentList[withTwoIDs](rows)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, int64(1), list[0].ID)
	assert.Equal(t, int64(2), list[0].Owner.ID)
}

func TestGetUnique(t *testing.T) {
	t.Run("row", func(t *testing.T) {
		rows := rowsFromValues(t, []string{"name", "city", "id"}, [][]driver.Value{{"Duda", "Recife", int64(9)}})
		p, err := GetUnique[person](rows)
		require.NoError(t, err)
		assert.Equal(t, &person{ID: 9, Name: "Duda", City: "Recife"}, p)
	})
	t.Run("no rows", func(t *testing.T) {
		empty, err := GetUnique[person](rowsFromValues(t, []string{"id", "name", "city"}, nil))
		require.NoError(t, err)
		assert.Nil(t, empty)
	})
}

// closeErrRows fails on Close, as pgx does for a statement that fails after
// its first row: a constraint checked at the end of INSERT … RETURNING.
type closeErrRows struct {
	driver.Rows
	err error
}

func (r closeErrRows) Close() error { return r.err }

func TestGetUnique_ReportsTheErrorOfClose(t *testing.T) {
	late := errors.New("constraint violated")
	db := sql.OpenDB(rowsConnector{closeErrRows{&fakeRowsOnce{}, late}})
	t.Cleanup(func() { db.Close() })
	rows, err := db.Query("INSERT INTO people RETURNING id")
	require.NoError(t, err)
	defer rows.Close()
	v, err := GetUnique[int64](rows)
	assert.ErrorIs(t, err, late)
	assert.Nil(t, v, "the row was not stored")
}

// fakeRowsOnce holds the single row (1).
type fakeRowsOnce struct{ done bool }

func (*fakeRowsOnce) Columns() []string { return []string{"id"} }
func (*fakeRowsOnce) Close() error      { return nil }
func (r *fakeRowsOnce) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done, dest[0] = true, int64(1)
	return nil
}

// rowsConnector answers every query with rows.
type rowsConnector struct{ rows driver.Rows }

func (c rowsConnector) Connect(context.Context) (driver.Conn, error) { return rowsConn(c), nil }
func (rowsConnector) Driver() driver.Driver                          { return nil }

type rowsConn struct{ rows driver.Rows }

func (rowsConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (rowsConn) Close() error                        { return nil }
func (rowsConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }
func (c rowsConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return c.rows, nil
}
