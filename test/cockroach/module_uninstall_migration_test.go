package cockroach

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/threeport/threeport/cmd/database-migrator/migrations"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestModuleUninstallColumnMigratesAnExistingDatabase covers 000020 on a database
// built before a module's uninstall was recorded, and on one 000001 built with
// the column already there.  A module registered before it isn't being
// uninstalled.
func TestModuleUninstallColumnMigratesAnExistingDatabase(t *testing.T) {
	t.Parallel()

	db := freshDatabase(t, "module_uninstall_migration")
	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	sqlDb, err := db.DB()
	require.NoError(t, err)
	present := func() bool { return db.Migrator().HasColumn(&api_v0.ModuleApi{}, "uninstall_started") }

	// a new install: 000001 builds the field from the model
	require.NoError(t, migrations.Up000001(ctx, nil))
	require.True(t, present())
	require.NoError(t, migrations.Up000020(ctx, sqlDb), "000020 finds it there")

	// a database built before the field, with a module on it
	require.NoError(t, migrations.Down000020(ctx, sqlDb))
	assert.False(t, present())
	require.NoError(t, migrations.Down000020(ctx, sqlDb), "a down migration with nothing left to remove")
	require.NoError(t, db.Omit("UninstallStarted").Create(&api_v0.ModuleApi{
		Name:     util.Ptr("example.com/widget-module-api"),
		Endpoint: util.Ptr("widget.example"),
	}).Error)

	require.NoError(t, migrations.Up000020(ctx, sqlDb))
	require.True(t, present())
	var module api_v0.ModuleApi
	require.NoError(t, db.First(&module).Error)
	require.NotNil(t, module.UninstallStarted)
	assert.False(t, *module.UninstallStarted)
}
