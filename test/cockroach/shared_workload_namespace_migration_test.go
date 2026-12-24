package cockroach

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/threeport/threeport/cmd/database-migrator/migrations"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
)

// TestSharedWorkloadNamespaceMigratesAnExistingDatabase covers 000019 on a
// database built before an instance could name a namespace owner, and on one
// that has the column already.
func TestSharedWorkloadNamespaceMigratesAnExistingDatabase(t *testing.T) {
	t.Parallel()

	// open an empty database
	db := freshDatabase(t, "shared_workload_namespace_migration")
	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	sqlDb, err := db.DB()
	require.NoError(t, err)
	requireColumn := func(expected bool) {
		t.Helper()
		for _, model := range []any{&api_v0.KubernetesWorkloadInstance{}, &api_v0.HelmWorkloadInstance{}} {
			require.Equal(t, expected, db.Migrator().HasColumn(
				model,
				"namespace_kubernetes_workload_instance_id",
			))
		}
	}

	// a new install builds the column from the model
	require.NoError(t, migrations.Up000001(ctx, nil))
	requireColumn(true)
	require.NoError(t, migrations.Up000019(ctx, sqlDb))

	// the down migration removes it, and removes nothing a second time
	require.NoError(t, migrations.Down000019(ctx, sqlDb))
	requireColumn(false)
	require.NoError(t, migrations.Down000019(ctx, sqlDb))

	// store an instance in the older table
	runtime, definition := createWorkloadParents(t, db)
	require.NoError(t, db.Exec(
		"INSERT INTO v0_kubernetes_workload_instances (name, kubernetes_runtime_instance_id, kubernetes_workload_definition_id) VALUES ('my-app', ?, ?)",
		*runtime.ID,
		*definition.ID,
	).Error)

	// the column is added, and the instance keeps its own namespace
	require.NoError(t, migrations.Up000019(ctx, sqlDb))
	requireColumn(true)
	var instance api_v0.KubernetesWorkloadInstance
	require.NoError(t, db.Where("name = ?", "my-app").First(&instance).Error)
	assert.Nil(t, instance.NamespaceKubernetesWorkloadInstanceID)
}
