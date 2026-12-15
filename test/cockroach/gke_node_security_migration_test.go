package cockroach

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/threeport/threeport/cmd/database-migrator/migrations"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
)

// TestGkeNodeSecurityMigratesAnExistingDatabase covers 000015 on a database
// built before GKE definitions and instances recorded secrets encryption,
// boot disks, Secure Boot and intranode visibility, as a deployed control
// plane's is: it adds the six columns to both tables, with the types 000001
// gives them.  On a database 000001 built with the fields already, it changes
// nothing, and its down migration removes them.
func TestGkeNodeSecurityMigratesAnExistingDatabase(t *testing.T) {
	t.Parallel()

	db := freshDatabase(t, "gke_node_security_migration")
	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	sqlDb, err := db.DB()
	require.NoError(t, err)
	columns := []string{"secrets_encryption_key", "boot_disk_type", "boot_disk_size_gb", "boot_disk_kms_key", "secure_boot", "intranode_visibility"}
	models := map[string]any{
		"v0_gcp_gke_kubernetes_runtime_definitions": &api_v0.GcpGkeKubernetesRuntimeDefinition{},
		"v0_gcp_gke_kubernetes_runtime_instances":   &api_v0.GcpGkeKubernetesRuntimeInstance{},
	}
	types := func() map[string]string {
		var rows []struct{ TableName, ColumnName, DataType string }
		require.NoError(t, db.Raw(
			"SELECT table_name, column_name, data_type FROM information_schema.columns WHERE table_name IN ? AND column_name IN ?",
			[]string{"v0_gcp_gke_kubernetes_runtime_definitions", "v0_gcp_gke_kubernetes_runtime_instances"}, columns,
		).Scan(&rows).Error)
		found := map[string]string{}
		for _, row := range rows {
			found[row.TableName+"."+row.ColumnName] = row.DataType
		}
		return found
	}
	present := func() int {
		count := 0
		for _, model := range models {
			for _, column := range columns {
				if db.Migrator().HasColumn(model, column) {
					count++
				}
			}
		}
		return count
	}

	// a new install: 000001 builds the fields from the models
	require.NoError(t, migrations.Up000001(ctx, nil))
	require.Equal(t, 2*len(columns), present())
	installed := types()
	require.Len(t, installed, 2*len(columns))
	require.NoError(t, migrations.Up000015(ctx, sqlDb), "000015 finds them there")

	// a database built before the fields
	require.NoError(t, migrations.Down000015(ctx, sqlDb))
	assert.Zero(t, present())
	require.NoError(t, migrations.Down000015(ctx, sqlDb), "a down migration with nothing left to remove")

	require.NoError(t, migrations.Up000015(ctx, sqlDb))
	assert.Equal(t, 2*len(columns), present())
	assert.Equal(t, installed, types(), "the types 000001 builds them with")
}

// TestGkeKubernetesApiAccessMigratesAnExistingDatabase covers 000017 on a
// database built before GKE instances recorded the Kubernetes API access
// their clusters run, as a deployed control plane's is: it adds the two
// columns to the instance table, with the types 000001 gives them, and sets
// them from each instance's definition, which could not change until now and
// is what the cluster runs.  An instance that already records its access is
// left as it is, on a database 000001 built with the fields already it
// changes nothing, and its down migration removes them.
func TestGkeKubernetesApiAccessMigratesAnExistingDatabase(t *testing.T) {
	t.Parallel()

	db := freshDatabase(t, "gke_kubernetes_api_access_migration")
	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	sqlDb, err := db.DB()
	require.NoError(t, err)
	columns := []string{"private_api", "allowed_cidrs"}
	instances := "v0_gcp_gke_kubernetes_runtime_instances"
	types := func() map[string]string {
		var rows []struct{ ColumnName, DataType string }
		require.NoError(t, db.Raw(
			"SELECT column_name, data_type FROM information_schema.columns WHERE table_name = ? AND column_name IN ?",
			instances, columns,
		).Scan(&rows).Error)
		found := map[string]string{}
		for _, row := range rows {
			found[row.ColumnName] = row.DataType
		}
		return found
	}

	// a new install: 000001 builds the fields from the models
	require.NoError(t, migrations.Up000001(ctx, nil))
	installed := types()
	require.Len(t, installed, len(columns))
	require.NoError(t, migrations.Up000017(ctx, sqlDb), "000017 finds them there")

	// a database built before the fields, with a private cluster, a public
	// one, and one that records what it runs
	require.NoError(t, migrations.Down000017(ctx, sqlDb))
	assert.Empty(t, types())
	require.NoError(t, migrations.Down000017(ctx, sqlDb), "a down migration with nothing left to remove")
	// the rows stand alone, so what they refer to isn't created
	for _, table := range []string{"v0_gcp_gke_kubernetes_runtime_definitions", instances} {
		var constraints []string
		require.NoError(t, db.Raw(
			"SELECT constraint_name FROM information_schema.table_constraints WHERE table_name = ? AND constraint_type = 'FOREIGN KEY'",
			table,
		).Scan(&constraints).Error)
		for _, constraint := range constraints {
			require.NoError(t, db.Exec("ALTER TABLE "+table+" DROP CONSTRAINT "+constraint).Error)
		}
	}
	for _, statement := range []string{
		`INSERT INTO v0_gcp_gke_kubernetes_runtime_definitions (id, name, zone_count, default_node_group_instance_type, default_node_group_initial_size, default_node_group_minimum_size, default_node_group_maximum_size, kubernetes_runtime_definition_id, private_api, allowed_cidrs)
			VALUES (1, 'private', 1, 'e2-medium', 1, 1, 1, 1, true, '["10.8.0.0/16"]'), (2, 'public', 1, 'e2-medium', 1, 1, 1, 2, false, NULL)`,
		`INSERT INTO v0_gcp_gke_kubernetes_runtime_instances (id, name, gcp_provider_id, gcp_gke_kubernetes_runtime_definition_id, kubernetes_runtime_instance_id)
			VALUES (1, 'private', 1, 1, 1), (2, 'public', 1, 2, 2)`,
	} {
		require.NoError(t, db.Exec(statement).Error)
	}

	require.NoError(t, migrations.Up000017(ctx, sqlDb))
	assert.Equal(t, installed, types(), "the types 000001 builds them with")
	type access struct {
		Name         string
		PrivateApi   *bool
		AllowedCidrs *string
	}
	read := func() map[string]access {
		var rows []access
		require.NoError(t, db.Raw("SELECT name, private_api, allowed_cidrs::STRING AS allowed_cidrs FROM "+instances).Scan(&rows).Error)
		found := map[string]access{}
		for _, row := range rows {
			found[row.Name] = row
		}
		return found
	}
	found := read()
	require.Len(t, found, 2)
	require.NotNil(t, found["private"].PrivateApi)
	assert.True(t, *found["private"].PrivateApi)
	require.NotNil(t, found["private"].AllowedCidrs)
	assert.JSONEq(t, `["10.8.0.0/16"]`, *found["private"].AllowedCidrs)
	require.NotNil(t, found["public"].PrivateApi)
	assert.False(t, *found["public"].PrivateApi)
	assert.Nil(t, found["public"].AllowedCidrs)

	// the controller records what it applied, and a run again keeps it
	require.NoError(t, db.Exec("UPDATE "+instances+" SET private_api = false WHERE name = 'private'").Error)
	require.NoError(t, migrations.Up000017(ctx, sqlDb))
	require.NotNil(t, read()["private"].PrivateApi)
	assert.False(t, *read()["private"].PrivateApi)
}
