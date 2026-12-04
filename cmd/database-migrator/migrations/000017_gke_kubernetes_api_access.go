package migrations

import (
	"context"
	"database/sql"
	"fmt"

	goose "github.com/pressly/goose/v3"
)

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000017, Down000017)
}

// gkeKubernetesApiAccessColumns are the columns of the Kubernetes API access
// a GKE instance records as applied, with their types.  The definition has
// them already.
var gkeKubernetesApiAccessColumns = [][2]string{
	{"private_api", "BOOL"},
	{"allowed_cidrs", "JSONB"},
}

// Up000017 adds the Kubernetes API access a GKE cluster runs to its
// instance, and records on each instance what its definition holds.  The
// definition's PrivateApi and AllowedCidrs could not be changed until now, so
// they are what each existing cluster runs, and an instance left without them
// would be asked to apply them again.  000001 builds its tables from the
// current models, so a database it created after the fields were added has
// them already, and each is added only where it is missing.
func Up000017(ctx context.Context, db *sql.DB) error {
	for _, column := range gkeKubernetesApiAccessColumns {
		statement := fmt.Sprintf("ALTER TABLE v0_gcp_gke_kubernetes_runtime_instances ADD COLUMN IF NOT EXISTS %s %s", column[0], column[1])
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("failed to run %q: %w", statement, err)
		}
	}

	// only an instance that records none, so a run again after the controller
	// recorded what it applied leaves that alone
	statement := `UPDATE v0_gcp_gke_kubernetes_runtime_instances AS i
SET private_api = d.private_api, allowed_cidrs = d.allowed_cidrs
FROM v0_gcp_gke_kubernetes_runtime_definitions AS d
WHERE i.gcp_gke_kubernetes_runtime_definition_id = d.id AND i.private_api IS NULL`
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("failed to run %q: %w", statement, err)
	}

	return nil
}

// Down000017 removes each column that is there, so it also cleans up after
// Up000017 failing part way.
func Down000017(ctx context.Context, db *sql.DB) error {
	for _, column := range gkeKubernetesApiAccessColumns {
		statement := fmt.Sprintf("ALTER TABLE v0_gcp_gke_kubernetes_runtime_instances DROP COLUMN IF EXISTS %s", column[0])
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("failed to run %q: %w", statement, err)
		}
	}

	return nil
}
