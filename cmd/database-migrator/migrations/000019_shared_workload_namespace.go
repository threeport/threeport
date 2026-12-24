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

// namespaceOwnerTables are the tables of the workload instances that can deploy
// into a namespace that a kubernetes workload instance owns.
var namespaceOwnerTables = []string{
	"v0_kubernetes_workload_instances",
	"v0_helm_workload_instances",
}

// Up000019 adds the namespace owner to kubernetes and helm workload instances.
// A row already there has none, so it keeps its own namespace.
// 000001 builds its tables from the current models, so the column is added
// only where it is missing.
func Up000019(ctx context.Context, db *sql.DB) error {
	for _, table := range namespaceOwnerTables {
		// add the column when an older table does not have it
		statement := "ALTER TABLE " + table +
			" ADD COLUMN IF NOT EXISTS namespace_kubernetes_workload_instance_id INT8"
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("failed to run %q: %w", statement, err)
		}
	}

	return nil
}

// Down000019 removes the namespace owner.
func Down000019(ctx context.Context, db *sql.DB) error {
	for _, table := range namespaceOwnerTables {
		// drop the column when it is there
		statement := "ALTER TABLE " + table +
			" DROP COLUMN IF EXISTS namespace_kubernetes_workload_instance_id"
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("failed to run %q: %w", statement, err)
		}
	}

	return nil
}
