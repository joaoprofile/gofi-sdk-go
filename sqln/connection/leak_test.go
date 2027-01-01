package connection

import (
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/joaoprofile/gofi-sdk-go/sqln/migrate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewConnection_PingFailureClosesPool(t *testing.T) {
	registerFakeDriverOnce()
	before := connCloses.Load()

	_, err := NewConnection(Config{Driver: DriverName(testDriverDSN), DSN: "fail-ping"})
	require.Error(t, err)
	assert.Greater(t, connCloses.Load(), before, "the opened pool must be closed on failure")
}

func TestConnection_CloseStopsPoolMonitor(t *testing.T) {
	registerFakeDriverOnce()
	base := runtime.NumGoroutine()
	var conns []*Connection
	for range 20 {
		conns = append(conns, newTestConnection("ok"))
	}
	for _, c := range conns {
		require.NoError(t, c.Close())
	}
	assert.Eventually(t, func() bool { return runtime.NumGoroutine() <= base+5 },
		2*time.Second, 20*time.Millisecond, "pool monitor goroutines leaked")
}

// failMigrationDriver cannot open the migration pool.
type failMigrationDriver struct{ fakeConnDriver }

func (failMigrationDriver) Name() DriverName { return "fail-migration" }
func (failMigrationDriver) MigrationConfig(cfg Config) Config {
	cfg.DSN = "migration"
	return cfg
}
func (d failMigrationDriver) Open(cfg Config) (*sql.DB, error) {
	if cfg.DSN == "migration" {
		return nil, errors.New("bad migration dsn")
	}
	return d.fakeConnDriver.Open(cfg)
}

func TestNewConnection_MigrationOpenFailureClosesPrimaryAndReplica(t *testing.T) {
	registerFakeDriverOnce()
	RegisterDriver(failMigrationDriver{})
	before := connCloses.Load()
	_, err := NewConnection(Config{Driver: "fail-migration", DSN: "ok", ReadDSN: "ok"}, WithMigrations(migrate.Config{}))
	require.ErrorContains(t, err, "bad migration dsn")
	assert.Equal(t, before+2, connCloses.Load(), "both pools must be closed on failure")
}
