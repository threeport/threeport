package migrations

import (
	"context"
	"database/sql"
	"fmt"

	goose "github.com/pressly/goose/v3"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000018, Down000018)
}

// Up000018 creates the kubernetes workload diff table when it is missing.
// 000001 builds its tables from the current models, so a database it created
// after the model was added has the table already.
func Up000018(ctx context.Context, db *sql.DB) error {
	// create the table an older database does not have
	gormDb, err := getGormDbFromContext(ctx)
	if err != nil {
		return err
	}
	if err := createMissingTables(gormDb, []interface{}{&v0.KubernetesWorkloadDiff{}}); err != nil {
		return err
	}

	return nil
}

// Down000018 drops the kubernetes workload diff table.
func Down000018(ctx context.Context, db *sql.DB) error {
	// drop the table when it is there
	statement := "DROP TABLE IF EXISTS v0_kubernetes_workload_diffs"
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	return nil
}
