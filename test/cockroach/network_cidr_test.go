package cockroach

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// The EKS runtimes these tests create are created reconciled, as for a
// cluster that already exists, so the API does not refuse them for having no
// AWS provider account.

// migrateRuntimeTables migrates the runtime tables, and the control plane
// tables whose children's pools a runtime's range is checked against, once: a
// second AutoMigrate of a table with a unique column fails on CockroachDB,
// which has no named constraint for it to find.
var migrateRuntimeTables = sync.OnceValue(func() error {
	return testDb.AutoMigrate(
		&api_v0.KubernetesRuntimeDefinition{},
		&api_v0.KubernetesRuntimeInstance{},
		&api_v0.ControlPlaneDefinition{},
		&api_v0.ControlPlaneInstance{},
	)
})

// setupRuntimeTables readies the runtime tables and the key their hooks
// encrypt with.
func setupRuntimeTables(t *testing.T) {
	t.Helper()
	key, err := encryption.GenerateKey()
	require.NoError(t, err)
	t.Setenv(encryption.KeyEnvVar, key)
	require.NoError(t, migrateRuntimeTables())
}

// TestNetworkRangesOnCockroach covers a kubernetes runtime instance's
// NetworkCidr on CockroachDB: the hooks refuse a range that overlaps another
// runtime's, the partial unique index refuses a duplicate that gets past them,
// and a deleted runtime frees its range.
func TestNetworkRangesOnCockroach(t *testing.T) {
	setupRuntimeTables(t)

	definition := &api_v0.KubernetesRuntimeDefinition{
		Definition:    api_v0.Definition{Name: util.Ptr("network-cidr-definition")},
		InfraProvider: util.Ptr(api_v0.KubernetesRuntimeInfraProviderEKS),
	}
	require.NoError(t, testDb.Create(definition).Error)
	create := func(db *gorm.DB, name, networkCidr string) (*api_v0.KubernetesRuntimeInstance, error) {
		instance := &api_v0.KubernetesRuntimeInstance{
			Instance:                      api_v0.Instance{Name: util.Ptr(name)},
			Location:                      util.Ptr("Local"),
			KubernetesRuntimeDefinitionID: definition.ID,
			NetworkCidr:                   util.Ptr(networkCidr),
			Reconciliation:                api_v0.Reconciliation{Reconciled: util.Ptr(true)},
		}
		return instance, db.Create(instance).Error
	}

	first, err := create(testDb, "network-cidr-first", "10.200.0.0/16")
	require.NoError(t, err)

	_, err = create(testDb, "network-cidr-holding-it", "10.200.0.0/15")
	assert.ErrorContains(t, err, "overlaps 10.200.0.0/16, the network range of kubernetes runtime instance network-cidr-first")

	_, err = create(testDb.Session(&gorm.Session{SkipHooks: true}), "network-cidr-duplicate", "10.200.0.0/16")
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "got %v", err)
	assert.Equal(t, "23505", pgErr.Code)

	require.NoError(t, testDb.Session(&gorm.Session{SkipHooks: true}).Delete(first).Error)
	_, err = create(testDb, "network-cidr-after-delete", "10.200.0.0/16")
	assert.NoError(t, err, "a deleted runtime's range is free again")
}

// TestTwoAllocationsToOneRuntimeOnCockroach covers two updates that give the
// same runtime a range at once.  Each loaded the runtime without one, so the
// second must read the row again, after the first commits, to see that its
// range is set.
func TestTwoAllocationsToOneRuntimeOnCockroach(t *testing.T) {
	setupRuntimeTables(t)

	definition := &api_v0.KubernetesRuntimeDefinition{
		Definition:    api_v0.Definition{Name: util.Ptr("network-cidr-race-definition")},
		InfraProvider: util.Ptr(api_v0.KubernetesRuntimeInfraProviderEKS),
	}
	require.NoError(t, testDb.Create(definition).Error)
	runtime := &api_v0.KubernetesRuntimeInstance{
		Instance:                      api_v0.Instance{Name: util.Ptr("network-cidr-race")},
		Location:                      util.Ptr("Local"),
		KubernetesRuntimeDefinitionID: definition.ID,
		Reconciliation:                api_v0.Reconciliation{Reconciled: util.Ptr(true)},
	}
	require.NoError(t, testDb.Create(runtime).Error)
	load := func() *api_v0.KubernetesRuntimeInstance {
		var loaded api_v0.KubernetesRuntimeInstance
		require.NoError(t, testDb.First(&loaded, *runtime.ID).Error)
		return &loaded
	}
	firstLoaded, secondLoaded := load(), load()

	// the first allocation holds its transaction open while the second starts
	first := testDb.Begin()
	// releases the row's lock if the test fails before the first commits;
	// after the commit it does nothing
	defer first.Rollback()
	require.NoError(t, first.Model(firstLoaded).Updates(&api_v0.KubernetesRuntimeInstance{
		NetworkCidr: util.Ptr("10.201.0.0/16"),
	}).Error)
	second := make(chan error, 1)
	go func() {
		second <- testDb.Model(secondLoaded).Updates(&api_v0.KubernetesRuntimeInstance{
			NetworkCidr: util.Ptr("10.202.0.0/16"),
		}).Error
	}()
	select {
	case err := <-second:
		t.Fatalf("the second allocation finished while the first held the row: %v", err)
	case <-time.After(2 * time.Second):
	}
	require.NoError(t, first.Commit().Error)

	select {
	case err := <-second:
		assert.ErrorContains(t, err, api_v0.ErrMsgNetworkCidrImmutable)
	case <-time.After(30 * time.Second):
		t.Fatal("the second allocation did not finish after the first committed")
	}
	assert.Equal(t, "10.201.0.0/16", *load().NetworkCidr)
}

// TestChildPoolsOnCockroach covers the pools of child control planes on
// CockroachDB: a child's pool can't overlap another child's, and a runtime's
// range can't overlap a child's pool, while this control plane's own pool
// holds its runtimes' ranges.
func TestChildPoolsOnCockroach(t *testing.T) {
	setupRuntimeTables(t)

	runtimeDefinition := &api_v0.KubernetesRuntimeDefinition{
		Definition:    api_v0.Definition{Name: util.Ptr("child-pool-runtime-definition")},
		InfraProvider: util.Ptr(api_v0.KubernetesRuntimeInfraProviderEKS),
	}
	require.NoError(t, testDb.Create(runtimeDefinition).Error)
	runtime := func(name string, networkCidr *string) error {
		return testDb.Create(&api_v0.KubernetesRuntimeInstance{
			Instance:                      api_v0.Instance{Name: util.Ptr(name)},
			Location:                      util.Ptr("Local"),
			KubernetesRuntimeDefinitionID: runtimeDefinition.ID,
			NetworkCidr:                   networkCidr,
			Reconciliation:                api_v0.Reconciliation{Reconciled: util.Ptr(true)},
		}).Error
	}
	require.NoError(t, runtime("child-pool-host", nil))
	var host api_v0.KubernetesRuntimeInstance
	require.NoError(t, testDb.Where("name = ?", "child-pool-host").First(&host).Error)
	controlPlaneDefinition := &api_v0.ControlPlaneDefinition{Definition: api_v0.Definition{Name: util.Ptr("child-pool-control-plane-definition")}}
	require.NoError(t, testDb.Create(controlPlaneDefinition).Error)
	controlPlane := func(name string, self bool, pool string) error {
		raw := datatypes.JSON(pool)
		return testDb.Create(&api_v0.ControlPlaneInstance{
			Instance:                    api_v0.Instance{Name: util.Ptr(name)},
			Namespace:                   util.Ptr("threeport-control-plane"),
			IsSelf:                      util.Ptr(self),
			ControlPlaneDefinitionID:    controlPlaneDefinition.ID,
			KubernetesRuntimeInstanceID: host.ID,
			NetworkCidrPool:             &raw,
		}).Error
	}

	require.NoError(t, controlPlane("child-pool-self", true, `["10.0.0.0/8"]`))
	require.NoError(t, controlPlane("child-pool-first", false, `["10.48.0.0/12"]`))
	err := controlPlane("child-pool-overlapping", false, `["10.48.0.0/16"]`)
	assert.ErrorContains(t, err, "overlaps 10.48.0.0/12, in the network range pool of child control plane child-pool-first")
	require.NoError(t, controlPlane("child-pool-second", false, `["10.64.0.0/12"]`))

	err = runtime("child-pool-inside-a-child", util.Ptr("10.50.0.0/16"))
	assert.ErrorContains(t, err, "NetworkCidr 10.50.0.0/16 overlaps 10.48.0.0/12, in the network range pool of child control plane child-pool-first")
	assert.NoError(t, runtime("child-pool-in-its-own-pool", util.Ptr("10.120.0.0/16")))
}

// TestADeletedChildsPoolStaysReservedOnCockroach covers deleting a child
// control plane with a pool on CockroachDB: the pool is recorded on this
// control plane's instance in the delete's transaction, and a runtime's range
// in it is refused.  It has a database of its own, which holds this control
// plane's one instance, as a control plane's does.
func TestADeletedChildsPoolStaysReservedOnCockroach(t *testing.T) {
	key, err := encryption.GenerateKey()
	require.NoError(t, err)
	t.Setenv(encryption.KeyEnvVar, key)
	db := freshDatabase(t, "reserved_pool")
	require.NoError(t, db.AutoMigrate(
		&api_v0.AttachedObjectReference{},
		&api_v0.KubernetesRuntimeDefinition{},
		&api_v0.KubernetesRuntimeInstance{},
		&api_v0.ControlPlaneDefinition{},
		&api_v0.ControlPlaneInstance{},
	))

	runtimeDefinition := &api_v0.KubernetesRuntimeDefinition{
		Definition:    api_v0.Definition{Name: util.Ptr("reserved-pool-runtime-definition")},
		InfraProvider: util.Ptr(api_v0.KubernetesRuntimeInfraProviderEKS),
	}
	require.NoError(t, db.Create(runtimeDefinition).Error)
	host := &api_v0.KubernetesRuntimeInstance{
		Instance:                      api_v0.Instance{Name: util.Ptr("reserved-pool-host")},
		Location:                      util.Ptr("Local"),
		KubernetesRuntimeDefinitionID: runtimeDefinition.ID,
		Reconciliation:                api_v0.Reconciliation{Reconciled: util.Ptr(true)},
	}
	require.NoError(t, db.Create(host).Error)
	controlPlaneDefinition := &api_v0.ControlPlaneDefinition{Definition: api_v0.Definition{Name: util.Ptr("reserved-pool-control-plane-definition")}}
	require.NoError(t, db.Create(controlPlaneDefinition).Error)
	controlPlane := func(name string, self bool, pool string) *api_v0.ControlPlaneInstance {
		raw := datatypes.JSON(pool)
		instance := &api_v0.ControlPlaneInstance{
			Instance:                    api_v0.Instance{Name: util.Ptr(name)},
			Namespace:                   util.Ptr("threeport-control-plane"),
			IsSelf:                      util.Ptr(self),
			ControlPlaneDefinitionID:    controlPlaneDefinition.ID,
			KubernetesRuntimeInstanceID: host.ID,
			NetworkCidrPool:             &raw,
		}
		require.NoError(t, db.Create(instance).Error)
		return instance
	}
	self := controlPlane("reserved-pool-self", true, `["10.0.0.0/8"]`)
	child := controlPlane("reserved-pool-child", false, `["10.32.0.0/12"]`)

	require.NoError(t, db.Delete(child).Error)
	var loaded api_v0.ControlPlaneInstance
	require.NoError(t, db.First(&loaded, *self.ID).Error)
	require.NotNil(t, loaded.ReservedNetworkCidrs)
	assert.JSONEq(t, `["10.32.0.0/12"]`, string(*loaded.ReservedNetworkCidrs))

	err = db.Create(&api_v0.KubernetesRuntimeInstance{
		Instance:                      api_v0.Instance{Name: util.Ptr("reserved-pool-runtime")},
		Location:                      util.Ptr("Local"),
		KubernetesRuntimeDefinitionID: runtimeDefinition.ID,
		NetworkCidr:                   util.Ptr("10.33.0.0/16"),
		Reconciliation:                api_v0.Reconciliation{Reconciled: util.Ptr(true)},
	}).Error
	assert.ErrorContains(t, err, "reserved for the clusters of a deleted child control plane")

	// a client writes back the row it read, its time as the API sent it: one
	// read before a second child's deletion would release that child's pool,
	// so it is refused, and one read after keeps or releases what it names
	read := func() *api_v0.ControlPlaneInstance {
		var row api_v0.ControlPlaneInstance
		require.NoError(t, db.First(&row, *self.ID).Error)
		encoded, err := json.Marshal(row)
		require.NoError(t, err)
		var sent api_v0.ControlPlaneInstance
		require.NoError(t, json.Unmarshal(encoded, &sent))
		return &sent
	}
	stale := read()
	second := controlPlane("reserved-pool-second-child", false, `["10.64.0.0/12"]`)
	require.NoError(t, db.Delete(second).Error)
	err = db.Omit("CreatedAt", "DeletedAt").Save(stale).Error
	assert.ErrorContains(t, err, "ReservedNetworkCidrs leaves out 10.64.0.0/12, and the control plane instance changed after it was read")
	current := read()
	assert.JSONEq(t, `["10.32.0.0/12", "10.64.0.0/12"]`, string(*current.ReservedNetworkCidrs))
	require.NoError(t, db.Omit("CreatedAt", "DeletedAt").Save(current).Error, "a row read after keeps every block")
	current = read()
	current.ReservedNetworkCidrs = util.Ptr(datatypes.JSON(`["10.64.0.0/12"]`))
	require.NoError(t, db.Omit("CreatedAt", "DeletedAt").Save(current).Error, "a row read after releases what it leaves out")
	assert.JSONEq(t, `["10.64.0.0/12"]`, string(*read().ReservedNetworkCidrs))
}
