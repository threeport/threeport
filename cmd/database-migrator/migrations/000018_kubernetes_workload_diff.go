package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	goose "github.com/pressly/goose/v3"
)

const kubernetesWorkloadDiffTable = "v0_kubernetes_workload_diffs"

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000018, Down000018)
}

// Up000018 creates the kubernetes workload diff table when it is missing.
// A database built from the current models already has the table.
func Up000018(ctx context.Context, db *sql.DB) error {
	// leave a table 000001 already created
	exists, err := workloadDiffTableExists(ctx, db)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	// create the table an older database does not have
	if err := createWorkloadDiffTable(ctx, db); err != nil {
		return err
	}

	return nil
}

// Down000018 drops the kubernetes workload diff table.
func Down000018(ctx context.Context, db *sql.DB) error {
	// drop the table when it is there
	statement := "DROP TABLE IF EXISTS " + kubernetesWorkloadDiffTable
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	return nil
}

// workloadDiffTableExists reports whether the diff table is already present.
func workloadDiffTableExists(ctx context.Context, db *sql.DB) (bool, error) {
	// read one column
	query := "SELECT id FROM " + kubernetesWorkloadDiffTable + " LIMIT 0"
	rows, err := db.QueryContext(ctx, query)
	if err == nil {
		return true, rows.Close()
	}
	if missingTable(err) {
		return false, nil
	}

	return false, fmt.Errorf("failed to read %s: %w", kubernetesWorkloadDiffTable, err)
}

// missingTable reports the sqlite and postgres errors for a table that is absent.
func missingTable(err error) bool {
	// match the sqlite and postgres missing-table errors
	message := err.Error()
	if strings.Contains(message, "no such table") {
		return true
	}

	return strings.Contains(message, "does not exist")
}

// createWorkloadDiffTable creates the diff table for the connected database.
func createWorkloadDiffTable(ctx context.Context, db *sql.DB) error {
	// sqlite and cockroach do not share a row-id default
	statement := workloadDiffTablePostgres
	if sqliteDatabase(ctx, db) {
		statement = workloadDiffTableSQLite
	}
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	// index the soft-delete column and the name the models declare
	for _, index := range []string{
		"CREATE INDEX IF NOT EXISTS idx_v0_kubernetes_workload_diffs_deleted_at ON " +
			kubernetesWorkloadDiffTable + " (deleted_at)",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_v0_kubernetes_workload_diffs_name ON " +
			kubernetesWorkloadDiffTable + " (name) WHERE deleted_at IS NULL",
	} {
		if _, err := db.ExecContext(ctx, index); err != nil {
			return fmt.Errorf("failed to run %q: %w", index, err)
		}
	}

	return nil
}

// sqliteDatabase reports whether db is sqlite.
func sqliteDatabase(ctx context.Context, db *sql.DB) bool {
	// sqlite_version is absent on cockroach
	var version string
	err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version)
	return err == nil
}

const workloadDiffTablePostgres = `
CREATE TABLE v0_kubernetes_workload_diffs (
  id INT8 NOT NULL DEFAULT unique_rowid() PRIMARY KEY,
  created_at TIMESTAMPTZ NULL,
  updated_at TIMESTAMPTZ NULL,
  deleted_at TIMESTAMPTZ NULL,
  reconciled BOOL NULL DEFAULT false,
  creation_acknowledged TIMESTAMPTZ NULL,
  creation_confirmed TIMESTAMPTZ NULL,
  creation_failed BOOL NULL DEFAULT false,
  deletion_scheduled TIMESTAMPTZ NULL,
  deletion_acknowledged TIMESTAMPTZ NULL,
  deletion_confirmed TIMESTAMPTZ NULL,
  interrupt_reconciliation BOOL NULL DEFAULT false,
  name STRING NOT NULL,
  kubernetes_runtime_instance_id INT8 NOT NULL,
  kubernetes_workload_instance_id INT8 NULL,
  baseline_kubernetes_workload_definition_id INT8 NOT NULL,
  yaml_document STRING NULL,
  diff STRING NULL
)`

const workloadDiffTableSQLite = `
CREATE TABLE v0_kubernetes_workload_diffs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at DATETIME NULL,
  updated_at DATETIME NULL,
  deleted_at DATETIME NULL,
  reconciled NUMERIC NULL DEFAULT 0,
  creation_acknowledged DATETIME NULL,
  creation_confirmed DATETIME NULL,
  creation_failed NUMERIC NULL DEFAULT 0,
  deletion_scheduled DATETIME NULL,
  deletion_acknowledged DATETIME NULL,
  deletion_confirmed DATETIME NULL,
  interrupt_reconciliation NUMERIC NULL DEFAULT 0,
  name TEXT NOT NULL,
  kubernetes_runtime_instance_id INTEGER NOT NULL,
  kubernetes_workload_instance_id INTEGER NULL,
  baseline_kubernetes_workload_definition_id INTEGER NOT NULL,
  yaml_document TEXT NULL,
  diff TEXT NULL
)`
