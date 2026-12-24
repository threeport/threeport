package v0

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	util "github.com/threeport/threeport/pkg/util/v0"
)

// setupHelmWorkloadInstanceDB returns an in-memory database that holds the
// helm workload instance table beside the kubernetes workload tables.
func setupHelmWorkloadInstanceDB(t *testing.T) *gorm.DB {
	t.Helper()

	// add the helm table to the kubernetes workload ones
	db := setupKubernetesWorkloadInstanceDB(t)
	require.NoError(t, db.AutoMigrate(&HelmWorkloadInstance{}))

	return db
}

// newTestHelmWorkloadInstance returns a helm workload instance with the
// required fields set.
func newTestHelmWorkloadInstance() *HelmWorkloadInstance {
	return &HelmWorkloadInstance{
		Instance:                    Instance{Name: util.Ptr("test-chart")},
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
		HelmWorkloadDefinitionID:    util.Ptr(uint(1)),
	}
}

// TestHelmNamespaceOwner_Create covers which namespace owners a new helm
// workload instance can name.
func TestHelmNamespaceOwner_Create(t *testing.T) {
	tests := []struct {
		name      string
		prepare   func(t *testing.T, db *gorm.DB, owner *KubernetesWorkloadInstance, instance *HelmWorkloadInstance)
		expectErr string
	}{
		{
			name:    "an instance with its own namespace is accepted",
			prepare: func(*testing.T, *gorm.DB, *KubernetesWorkloadInstance, *HelmWorkloadInstance) {},
		},
		{
			name: "an instance that does not exist is rejected",
			prepare: func(_ *testing.T, _ *gorm.DB, owner *KubernetesWorkloadInstance, instance *HelmWorkloadInstance) {
				instance.NamespaceKubernetesWorkloadInstanceID = util.Ptr(*owner.ID + 100)
			},
			expectErr: "not found",
		},
		{
			name: "an instance in another runtime is rejected",
			prepare: func(_ *testing.T, _ *gorm.DB, _ *KubernetesWorkloadInstance, instance *HelmWorkloadInstance) {
				instance.KubernetesRuntimeInstanceID = util.Ptr(uint(2))
			},
			expectErr: "same kubernetes runtime",
		},
		{
			name: "an instance being deleted is rejected",
			prepare: func(t *testing.T, db *gorm.DB, owner *KubernetesWorkloadInstance, _ *HelmWorkloadInstance) {
				require.NoError(t, db.Model(owner).UpdateColumn("deletion_scheduled", time.Now()).Error)
			},
			expectErr: "is being deleted",
		},
		{
			name: "an owner beside a release namespace is rejected",
			prepare: func(_ *testing.T, _ *gorm.DB, _ *KubernetesWorkloadInstance, instance *HelmWorkloadInstance) {
				instance.ReleaseNamespace = util.Ptr("my-app")
			},
			expectErr: "ReleaseNamespace must be unset",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// point a new instance at the owner, then apply the case
			db := setupHelmWorkloadInstanceDB(t)
			owner := createNamespaceOwner(t, db)
			instance := newTestHelmWorkloadInstance()
			instance.NamespaceKubernetesWorkloadInstanceID = owner.ID
			tt.prepare(t, db, owner, instance)

			// a rejection names its reason
			err := db.Create(instance).Error
			if tt.expectErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.expectErr)
		})
	}
}

// TestHelmNamespaceOwner_BlocksDeletingTheOwner covers the relationship that
// keeps a namespace while a chart is deployed into it.
func TestHelmNamespaceOwner_BlocksDeletingTheOwner(t *testing.T) {
	// join the owner's namespace
	db := setupHelmWorkloadInstanceDB(t)
	owner := createNamespaceOwner(t, db)
	instance := newTestHelmWorkloadInstance()
	instance.NamespaceKubernetesWorkloadInstanceID = owner.ID
	require.NoError(t, db.Create(instance).Error)

	// neither the delete nor the write that schedules it is accepted
	var blocked *BlockedDeleteError
	require.ErrorAs(t, CheckBlockingAttachedObjectReferences(db, owner), &blocked)
	require.ErrorAs(t, db.Model(owner).Updates(&KubernetesWorkloadInstance{
		Reconciliation: Reconciliation{DeletionScheduled: util.Ptr(time.Now())},
	}).Error, &blocked)
}

// TestHelmNamespaceOwner_ImmutableOnUpdate covers both update call shapes: a
// running chart can't be moved between namespaces.
func TestHelmNamespaceOwner_ImmutableOnUpdate(t *testing.T) {
	t.Run("PATCH that sets an owner is rejected", func(t *testing.T) {
		db := setupHelmWorkloadInstanceDB(t)
		owner := createNamespaceOwner(t, db)
		instance := newTestHelmWorkloadInstance()
		require.NoError(t, db.Create(instance).Error)

		err := db.Model(instance).
			Updates(&HelmWorkloadInstance{NamespaceKubernetesWorkloadInstanceID: owner.ID}).Error
		require.ErrorContains(t, err, "can only be set when the instance is created")
	})

	t.Run("PUT that clears the owner is rejected", func(t *testing.T) {
		db := setupHelmWorkloadInstanceDB(t)
		instance := newTestHelmWorkloadInstance()
		instance.NamespaceKubernetesWorkloadInstanceID = createNamespaceOwner(t, db).ID
		require.NoError(t, db.Create(instance).Error)

		instance.NamespaceKubernetesWorkloadInstanceID = nil
		require.Error(t, db.Save(instance).Error)
	})
}

// TestReleaseNamespace_ImmutableOnceSet covers the namespace helm stores a
// release in: a change would leave the installed release behind.
func TestReleaseNamespace_ImmutableOnceSet(t *testing.T) {
	const expectErr = "ReleaseNamespace can't be changed"

	// patch sets the release namespace with a partial update
	patch := func(namespace string) func(*gorm.DB, *HelmWorkloadInstance) error {
		return func(db *gorm.DB, instance *HelmWorkloadInstance) error {
			return db.Model(instance).Updates(&HelmWorkloadInstance{ReleaseNamespace: &namespace}).Error
		}
	}

	tests := []struct {
		name      string
		stored    *string
		update    func(db *gorm.DB, instance *HelmWorkloadInstance) error
		expectErr string
	}{
		{
			name:   "PATCH that sets it the first time is accepted",
			update: patch("my-app"),
		},
		{
			name:   "PATCH that sets an empty one is accepted",
			stored: util.Ptr(""),
			update: patch("my-app"),
		},
		{
			name:      "PATCH that changes it is rejected",
			stored:    util.Ptr("my-app"),
			update:    patch("other"),
			expectErr: expectErr,
		},
		{
			name:   "PUT that clears it is rejected",
			stored: util.Ptr("my-app"),
			update: func(db *gorm.DB, instance *HelmWorkloadInstance) error {
				instance.ReleaseNamespace = nil
				return db.Save(instance).Error
			},
			expectErr: expectErr,
		},
		{
			name:   "PUT that repeats it is accepted",
			stored: util.Ptr("my-app"),
			update: func(db *gorm.DB, instance *HelmWorkloadInstance) error {
				instance.Name = util.Ptr("renamed")
				return db.Save(instance).Error
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// store an instance, then update it
			db := setupHelmWorkloadInstanceDB(t)
			instance := newTestHelmWorkloadInstance()
			instance.ReleaseNamespace = tt.stored
			require.NoError(t, db.Create(instance).Error)
			err := tt.update(db, instance)

			// a rejection names its reason
			if tt.expectErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.expectErr)
		})
	}
}
