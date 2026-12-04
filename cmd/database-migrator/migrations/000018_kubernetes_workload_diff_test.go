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

	// the name and version columns are present
	rows, err := sqlDB.Query("SELECT name, current_version, new_version FROM v0_kubernetes_workload_diffs LIMIT 0")
	require.NoError(t, err)
	columns, err := rows.Columns()
	require.NoError(t, err)
	require.Equal(t, []string{"name", "current_version", "new_version"}, columns)
	require.NoError(t, rows.Close())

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
