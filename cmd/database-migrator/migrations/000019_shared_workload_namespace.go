package migrations

import (
	"context"
	"database/sql"
	"fmt"

	goose "github.com/pressly/goose/v3"
)

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000019, Down000019)
}

// Up000019 adds the namespace owner to a kubernetes workload instance.
// A row already there has none, so it keeps its own namespace.
// 000001 builds its tables from the current models, so the column is added
// only where it is missing.
func Up000019(ctx context.Context, db *sql.DB) error {
	// add the column when an older table does not have it
	statement := "ALTER TABLE v0_kubernetes_workload_instances " +
		"ADD COLUMN IF NOT EXISTS namespace_kubernetes_workload_instance_id INT8"
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	return nil
}

// Down000019 removes the namespace owner.
func Down000019(ctx context.Context, db *sql.DB) error {
	// drop the column when it is there
	statement := "ALTER TABLE v0_kubernetes_workload_instances " +
		"DROP COLUMN IF EXISTS namespace_kubernetes_workload_instance_id"
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	return nil
}
