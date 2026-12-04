package sqln

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/joaoprofile/gofi-sdk-go/sqln/connection"
	_ "github.com/joaoprofile/gofi-sdk-go/sqln/driver/postgres"
	"github.com/joaoprofile/gofi-sdk-go/sqln/pagination"
)

type itPageItem struct {
	ID    int64   `db:"id"`
	Title string  `db:"title"`
	Stock int64   `db:"stock"`
	Price float64 `db:"price"`
}

// Set GOFI_IT_POSTGRES_DSN (eval "$(.github/scripts/it-postgres.sh)") to run it.
// Every page by key must hold the same rows, in the same order, as the page
// cut on the page query itself.
func TestIntegration_PostgresPageKeysMatchPlainPaging(t *testing.T) {
	dsn := os.Getenv("GOFI_IT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOFI_IT_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	conn, err := connection.NewConnection(connection.Config{Driver: connection.DriverPostgres, DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	db := conn.DB()

	for _, s := range []string{
		"DROP TABLE IF EXISTS it_pk_price", "DROP TABLE IF EXISTS it_pk_item",
		"CREATE TABLE it_pk_item (id bigint PRIMARY KEY, company int NOT NULL, title text NOT NULL, stock int NOT NULL)",
		"CREATE TABLE it_pk_price (item_id bigint PRIMARY KEY REFERENCES it_pk_item (id), price numeric NOT NULL)",
		"INSERT INTO it_pk_item SELECT g, g % 3, 'item ' || (g % 17), g % 7 FROM generate_series(1, 300) g",
		"INSERT INTO it_pk_price SELECT id, id * 1.5 FROM it_pk_item WHERE id % 4 <> 0",
	} {
		_, err := db.ExecContext(ctx, s)
		require.NoError(t, err, s)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_pk_price")
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS it_pk_item")
	})

	const from = " FROM it_pk_item i LEFT JOIN it_pk_price pr ON pr.item_id = i.id WHERE i.company = $1"
	const page = "SELECT i.id, i.title, i.stock, COALESCE(pr.price, 0)::float8 AS price" + from
	const keys = "SELECT i.id" + from

	sorts := map[string][]pagination.Sort{
		"id":    {pagination.NewSort("id", pagination.ASC)},
		"title": {pagination.NewSort("i.title", pagination.ASC), pagination.NewSort("id", pagination.ASC)},
		"stock": {pagination.NewSort("i.stock", pagination.DESC), pagination.NewSort("id", pagination.DESC)},
		"price": {pagination.NewSort("pr.price", pagination.DESC), pagination.NewSort("id", pagination.ASC)},
	}
	for name, sort := range sorts {
		for p := uint16(0); p <= 12; p++ {
			pr := func() *pagination.PageRequest { return pagination.NewPageRequest(p, 9, sort) }
			plain, err := Find[itPageItem](ctx, page, 1).WithConnection(conn).WithPage(pr()).PagedList()
			require.NoError(t, err)
			keyed, err := Find[itPageItem](ctx, page, 1).WithConnection(conn).WithPage(pr()).WithPageKeys("id", keys).PagedList()
			require.NoError(t, err)

			label := fmt.Sprintf("%s page %d", name, p)
			require.Equal(t, plain.TotalElements, keyed.TotalElements, label)
			require.Equal(t, plain.Content, keyed.Content, label)
			if p == 12 {
				require.Empty(t, keyed.Content, label+": past the last page")
			}
		}
	}
}
