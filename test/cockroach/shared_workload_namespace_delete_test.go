package cockroach

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestAJoinBlocksAConcurrentDeleteOfTheNamespaceOwner covers an owner whose
// deletion is scheduled while another workload is joining its namespace: the
// delete waits for the join to commit, and is then refused.
func TestAJoinBlocksAConcurrentDeleteOfTheNamespaceOwner(t *testing.T) {
	t.Parallel()

	t.Run("kubernetes workload", func(t *testing.T) {
		checkJoinBlocksDelete(
			t,
			"shared_kubernetes_workload_namespace_delete",
			func(owner *api_v0.KubernetesWorkloadInstance, _ *api_v0.HelmWorkloadDefinition) any {
				return &api_v0.KubernetesWorkloadInstance{
					Instance:                              api_v0.Instance{Name: util.Ptr("joined")},
					KubernetesRuntimeInstanceID:           owner.KubernetesRuntimeInstanceID,
					KubernetesWorkloadDefinitionID:        owner.KubernetesWorkloadDefinitionID,
					NamespaceKubernetesWorkloadInstanceID: owner.ID,
				}
			},
		)
	})

	t.Run("helm workload", func(t *testing.T) {
		checkJoinBlocksDelete(
			t,
			"shared_helm_workload_namespace_delete",
			func(owner *api_v0.KubernetesWorkloadInstance, definition *api_v0.HelmWorkloadDefinition) any {
				return &api_v0.HelmWorkloadInstance{
					Instance:                              api_v0.Instance{Name: util.Ptr("joined")},
					KubernetesRuntimeInstanceID:           owner.KubernetesRuntimeInstanceID,
					HelmWorkloadDefinitionID:              definition.ID,
					NamespaceKubernetesWorkloadInstanceID: owner.ID,
				}
			},
		)
	})
}

// checkJoinBlocksDelete schedules the deletion of a namespace owner while a
// transaction that creates the workload given is open.
func checkJoinBlocksDelete(
	t *testing.T,
	databaseName string,
	newJoined func(*api_v0.KubernetesWorkloadInstance, *api_v0.HelmWorkloadDefinition) any,
) {
	t.Helper()

	// create the tables and store an owner
	db := freshDatabase(t, databaseName)
	require.NoError(t, db.AutoMigrate(
		&api_v0.KubernetesRuntimeDefinition{},
		&api_v0.KubernetesRuntimeInstance{},
		&api_v0.KubernetesWorkloadDefinition{},
		&api_v0.KubernetesWorkloadInstance{},
		&api_v0.HelmWorkloadDefinition{},
		&api_v0.HelmWorkloadInstance{},
		&api_v0.AttachedObjectReference{},
	))
	runtime, definition := createWorkloadParents(t, db)
	helmWorkloadDefinition := &api_v0.HelmWorkloadDefinition{
		Definition: api_v0.Definition{Name: util.Ptr("chart")},
		Repo:       util.Ptr("https://charts.example.com"),
		Chart:      util.Ptr("chart"),
	}
	require.NoError(t, db.Create(helmWorkloadDefinition).Error)
	owner := &api_v0.KubernetesWorkloadInstance{
		Instance:                       api_v0.Instance{Name: util.Ptr("owner")},
		KubernetesRuntimeInstanceID:    runtime.ID,
		KubernetesWorkloadDefinitionID: definition.ID,
	}
	require.NoError(t, db.Create(owner).Error)
	require.NoError(t, api_v0.CheckBlockingAttachedObjectReferences(db, owner))

	// schedule the owner's deletion while a join is open
	deleted := make(chan error, 1)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(newJoined(owner, helmWorkloadDefinition)).Error; err != nil {
			return err
		}
		go func() {
			deleted <- db.Model(owner).Updates(&api_v0.KubernetesWorkloadInstance{
				Reconciliation: api_v0.Reconciliation{DeletionScheduled: util.Ptr(time.Now())},
			}).Error
		}()

		// the delete is still waiting when the join commits
		select {
		case err := <-deleted:
			t.Errorf("the delete did not wait for the join: %v", err)
			deleted <- err
		case <-time.After(500 * time.Millisecond):
		}
		return nil
	}))

	// the delete finds the instance that joined
	var blocked *api_v0.BlockedDeleteError
	require.ErrorAs(t, <-deleted, &blocked)
	var stored api_v0.KubernetesWorkloadInstance
	require.NoError(t, db.First(&stored, *owner.ID).Error)
	require.Nil(t, stored.DeletionScheduled)
}

// createWorkloadParents stores the runtime and the definition that a workload
// instance references.
func createWorkloadParents(
	t *testing.T,
	database *gorm.DB,
) (*api_v0.KubernetesRuntimeInstance, *api_v0.KubernetesWorkloadDefinition) {
	t.Helper()

	// skip the encryption hooks, which need a key
	db := database.Session(&gorm.Session{SkipHooks: true})

	// store a runtime
	runtimeDefinition := &api_v0.KubernetesRuntimeDefinition{
		Definition:    api_v0.Definition{Name: util.Ptr("runtime")},
		InfraProvider: util.Ptr("kind"),
	}
	require.NoError(t, db.Create(runtimeDefinition).Error)
	runtime := &api_v0.KubernetesRuntimeInstance{
		Instance:                      api_v0.Instance{Name: util.Ptr("runtime")},
		Location:                      util.Ptr("NorthAmerica:NewYork"),
		KubernetesRuntimeDefinitionID: runtimeDefinition.ID,
	}
	require.NoError(t, db.Create(runtime).Error)

	// store a workload definition
	definition := &api_v0.KubernetesWorkloadDefinition{
		Definition:   api_v0.Definition{Name: util.Ptr("workload")},
		YAMLDocument: util.Ptr("kind: ConfigMap"),
	}
	require.NoError(t, db.Create(definition).Error)

	return runtime, definition
}
