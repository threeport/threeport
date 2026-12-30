package migrations

import (
	"context"
	"database/sql"
	"fmt"

	goose "github.com/pressly/goose/v3"
)

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000020, Down000020)
}

// Up000020 adds the field that records that a module is being uninstalled.  No
// module already registered is.  000001 builds its tables from the current
// models, so a database it created after the field was added has the column
// already, and it is added only where it is missing.
func Up000020(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(
		ctx,
		"ALTER TABLE v0_module_apis ADD COLUMN IF NOT EXISTS uninstall_started BOOL DEFAULT false",
	); err != nil {
		return fmt.Errorf("failed to add the module uninstall column: %w", err)
	}

	return nil
}

// Down000020 removes the column.
func Down000020(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(
		ctx,
		"ALTER TABLE v0_module_apis DROP COLUMN IF EXISTS uninstall_started",
	); err != nil {
		return fmt.Errorf("failed to drop the module uninstall column: %w", err)
	}

	return nil
}
