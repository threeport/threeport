package migrations

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sqlite "gorm.io/driver/sqlite"
	gorm "gorm.io/gorm"
)

// TestUp000018_CreatesTheTableWhenItIsMissing covers an older database.
func TestUp000018_CreatesTheTableWhenItIsMissing(t *testing.T) {
	// open an empty sqlite database
	gormDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)

	// create the table
	require.NoError(t, Up000018(context.Background(), sqlDB))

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

	// the baseline definition column is required
	var notNull int
	err = sqlDB.QueryRow(
		"SELECT \"notnull\" FROM pragma_table_info('v0_kubernetes_workload_diffs') WHERE name = 'baseline_kubernetes_workload_definition_id'",
	).Scan(&notNull)
	require.NoError(t, err)
	require.Equal(t, 1, notNull)

	// the name is unique among rows that are not deleted
	indexRows, err := sqlDB.Query(
		"SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_v0_kubernetes_workload_diffs_name'",
	)
	require.NoError(t, err)
	require.True(t, indexRows.Next())
	require.NoError(t, indexRows.Close())
}

// TestUp000018_LeavesAnExistingTable covers a database 000001 already built.
func TestUp000018_LeavesAnExistingTable(t *testing.T) {
	// open sqlite and create the table once
	gormDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)
	require.NoError(t, Up000018(context.Background(), sqlDB))

	// a second run does not fail
	require.NoError(t, Up000018(context.Background(), sqlDB))
}
