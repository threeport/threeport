package migrations

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	sqlite "gorm.io/driver/sqlite"
	gorm "gorm.io/gorm"
)

// migrationDB opens sqlite and returns a context the migrator can read.
func migrationDB(t *testing.T) (context.Context, *sql.DB) {
	t.Helper()

	// open an empty sqlite database
	gormDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)

	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	return context.WithValue(context.Background(), "gormdb", gormDB), sqlDB
}

// TestUp000018_CreatesTheTableWhenItIsMissing covers an older database.
func TestUp000018_CreatesTheTableWhenItIsMissing(t *testing.T) {
	// open an empty sqlite database
	ctx, sqlDB := migrationDB(t)

	// create the table
	require.NoError(t, Up000018(ctx, sqlDB))

	// the name column is present
	rows, err := sqlDB.Query("SELECT name FROM v0_kubernetes_workload_diffs LIMIT 0")
	require.NoError(t, err)
	columns, err := rows.Columns()
	require.NoError(t, err)
	require.Equal(t, []string{"name"}, columns)
	require.NoError(t, rows.Close())

	// the version columns are absent
	versionRows, err := sqlDB.Query(
		"SELECT name FROM pragma_table_info('v0_kubernetes_workload_diffs') WHERE name IN ('current_version', 'new_version')",
	)
	require.NoError(t, err)
	require.False(t, versionRows.Next())
	require.NoError(t, versionRows.Close())

	// the instance column is required
	var notNull int
	err = sqlDB.QueryRow(
		"SELECT \"notnull\" FROM pragma_table_info('v0_kubernetes_workload_diffs') WHERE name = 'kubernetes_workload_instance_id'",
	).Scan(&notNull)
	require.NoError(t, err)
	require.Equal(t, 1, notNull)

	// the runtime and the baseline definition are read from the instance
	absent, err := sqlDB.Query(
		"SELECT name FROM pragma_table_info('v0_kubernetes_workload_diffs') WHERE name IN ('kubernetes_runtime_instance_id', 'baseline_kubernetes_workload_definition_id')",
	)
	require.NoError(t, err)
	require.False(t, absent.Next())
	require.NoError(t, absent.Close())

	// the name is unique among rows that are not deleted
	indexRows, err := sqlDB.Query(
		"SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_v0_kubernetes_workload_diffs_name'",
	)
	require.NoError(t, err)
	require.True(t, indexRows.Next())
	require.NoError(t, indexRows.Close())
}

// TestUp000018_LeavesAnExistingTable covers a second run on a table already there.
func TestUp000018_LeavesAnExistingTable(t *testing.T) {
	// open sqlite and create the table once
	ctx, sqlDB := migrationDB(t)
	require.NoError(t, Up000018(ctx, sqlDB))

	// a second run does not fail
	require.NoError(t, Up000018(ctx, sqlDB))
}
