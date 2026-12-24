package v0

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	// configMapManifest is a manifest that leaves its namespace to threeport.
	configMapManifest = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: my-app\n"

	// namespaceManifest is a manifest that includes its own namespace.
	namespaceManifest = configMapManifest + "---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: my-app\n"
)

// setupKubernetesWorkloadInstanceDB returns an in-memory sqlite DB with the
// kubernetes workload tables migrated, a definition with ID 1 stored, and the
// AttachedObjectReference table the relationship-tagged-field dispatcher
// consults on every create/update.
func setupKubernetesWorkloadInstanceDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&KubernetesWorkloadDefinition{},
		&KubernetesWorkloadInstance{},
		&AttachedObjectReference{},
	))
	require.NoError(t, db.Create(&KubernetesWorkloadDefinition{
		Definition:   Definition{Name: util.Ptr("test-definition")},
		YAMLDocument: util.Ptr(configMapManifest),
	}).Error)
	return db
}

// newTestKubernetesWorkloadInstance returns a KubernetesWorkloadInstance
// with the required fields set, ready to Create against
// setupKubernetesWorkloadInstanceDB's schema.
func newTestKubernetesWorkloadInstance() *KubernetesWorkloadInstance {
	return &KubernetesWorkloadInstance{
		Instance:                       Instance{Name: util.Ptr("test-instance")},
		KubernetesRuntimeInstanceID:    util.Ptr(uint(1)),
		KubernetesWorkloadDefinitionID: util.Ptr(uint(1)),
	}
}

// TestValidateKustomizeOverlaySize_Create covers the create path: an
// oversized KustomizeOverlay must be rejected, and one at or under the
// limit must be accepted.
func TestValidateKustomizeOverlaySize_Create(t *testing.T) {
	tests := []struct {
		name      string
		size      int
		expectErr bool
	}{
		{"nil overlay", -1, false},
		{"well under limit", 10, false},
		{"exactly at limit", MaxKustomizeOverlayBytes, false},
		{"one byte over limit", MaxKustomizeOverlayBytes + 1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := setupKubernetesWorkloadInstanceDB(t)
			instance := newTestKubernetesWorkloadInstance()
			if tt.size >= 0 {
				overlay := strings.Repeat("a", tt.size)
				instance.KustomizeOverlay = &overlay
			}

			err := db.Create(instance).Error
			if tt.expectErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "exceeds the")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateKustomizeOverlayImmutable_Update covers the two GORM call
// shapes a PATCH/PUT can take (see pkg/api/lib/v0/update_helpers.go):
// Updates (partial, PATCH) and Save (full replace, PUT). KustomizeOverlay
// must be rejected as immutable under both shapes whenever it actually
// changes - the reconciler only renders it once, at instance creation
// (v0KubernetesWorkloadInstanceCreated), and never re-renders on update, so
// an accepted change would otherwise persist in the database while never
// reaching the cluster.
func TestValidateKustomizeOverlayImmutable_Update(t *testing.T) {
	original := strings.Repeat("a", 10)
	different := strings.Repeat("b", 10)

	t.Run("PATCH (Updates) rejects changing an existing overlay", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.KustomizeOverlay = &original
		require.NoError(t, db.Create(instance).Error)

		err := db.Model(instance).
			Updates(&KubernetesWorkloadInstance{KustomizeOverlay: &different}).Error
		require.Error(t, err)
		require.Contains(t, err.Error(), "immutable")
	})

	t.Run("PATCH (Updates) rejects setting a previously-nil overlay", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		require.NoError(t, db.Create(instance).Error)

		err := db.Model(instance).
			Updates(&KubernetesWorkloadInstance{KustomizeOverlay: &original}).Error
		require.Error(t, err)
		require.Contains(t, err.Error(), "immutable")
	})

	t.Run("PATCH (Updates) leaving KustomizeOverlay unset does not trip the immutability check", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.KustomizeOverlay = &original
		require.NoError(t, db.Create(instance).Error)

		newName := "renamed"
		err := db.Model(instance).
			Updates(&KubernetesWorkloadInstance{Instance: Instance{Name: &newName}}).Error
		require.NoError(t, err)
	})

	t.Run("PUT (Save) rejects changing an existing overlay", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.KustomizeOverlay = &original
		require.NoError(t, db.Create(instance).Error)

		instance.KustomizeOverlay = &different
		err := db.Save(instance).Error
		require.Error(t, err)
		require.Contains(t, err.Error(), "immutable")
	})

	t.Run("PUT (Save) accepts resending the same overlay value unchanged", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.KustomizeOverlay = &original
		require.NoError(t, db.Create(instance).Error)

		instance.Name = util.Ptr("renamed")
		err := db.Save(instance).Error
		require.NoError(t, err)
	})
}

// createNamespaceOwner stores an instance that has its own namespace.
func createNamespaceOwner(t *testing.T, db *gorm.DB) *KubernetesWorkloadInstance {
	t.Helper()

	// name it apart from the instance under test
	owner := newTestKubernetesWorkloadInstance()
	owner.Name = util.Ptr("namespace-owner")
	require.NoError(t, db.Create(owner).Error)

	return owner
}

// TestNamespaceOwner_Create covers which instances can hold the namespace a
// new instance deploys into.
func TestNamespaceOwner_Create(t *testing.T) {
	tests := []struct {
		name      string
		prepare   func(t *testing.T, db *gorm.DB, owner, instance *KubernetesWorkloadInstance)
		expectErr string
	}{
		{
			name:    "an instance with its own namespace is accepted",
			prepare: func(*testing.T, *gorm.DB, *KubernetesWorkloadInstance, *KubernetesWorkloadInstance) {},
		},
		{
			name: "an instance that does not exist is rejected",
			prepare: func(_ *testing.T, _ *gorm.DB, owner, instance *KubernetesWorkloadInstance) {
				instance.NamespaceKubernetesWorkloadInstanceID = util.Ptr(*owner.ID + 100)
			},
			expectErr: "not found",
		},
		{
			name: "an instance in another runtime is rejected",
			prepare: func(_ *testing.T, _ *gorm.DB, _, instance *KubernetesWorkloadInstance) {
				instance.KubernetesRuntimeInstanceID = util.Ptr(uint(2))
			},
			expectErr: "same kubernetes runtime",
		},
		{
			name: "an instance being deleted is rejected",
			prepare: func(t *testing.T, db *gorm.DB, owner, _ *KubernetesWorkloadInstance) {
				require.NoError(t, db.Model(owner).UpdateColumn("deletion_scheduled", time.Now()).Error)
			},
			expectErr: "is being deleted",
		},
		{
			name: "an instance that shares a namespace itself is rejected",
			prepare: func(t *testing.T, db *gorm.DB, owner, instance *KubernetesWorkloadInstance) {
				joined := newTestKubernetesWorkloadInstance()
				joined.Name = util.Ptr("joined")
				joined.NamespaceKubernetesWorkloadInstanceID = owner.ID
				require.NoError(t, db.Create(joined).Error)
				instance.NamespaceKubernetesWorkloadInstanceID = joined.ID
			},
			expectErr: "use that instance instead",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// point a new instance at the owner, then apply the case
			db := setupKubernetesWorkloadInstanceDB(t)
			owner := createNamespaceOwner(t, db)
			instance := newTestKubernetesWorkloadInstance()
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

// TestNamespaceOwner_BlocksDeletingTheOwner covers the relationship the field
// declares, which keeps a namespace while another instance deploys into it.
func TestNamespaceOwner_BlocksDeletingTheOwner(t *testing.T) {
	// nothing blocks an owner no instance has joined
	db := setupKubernetesWorkloadInstanceDB(t)
	owner := createNamespaceOwner(t, db)
	require.NoError(t, CheckBlockingAttachedObjectReferences(db, owner))

	// an instance that joins blocks the owner's deletion
	instance := newTestKubernetesWorkloadInstance()
	instance.NamespaceKubernetesWorkloadInstanceID = owner.ID
	require.NoError(t, db.Create(instance).Error)
	var blocked *BlockedDeleteError
	require.ErrorAs(t, CheckBlockingAttachedObjectReferences(db, owner), &blocked)

	// so does the write that schedules it, for a join after the first check
	scheduled := &KubernetesWorkloadInstance{
		Reconciliation: Reconciliation{DeletionScheduled: util.Ptr(time.Now())},
	}
	require.ErrorAs(t, db.Model(owner).Updates(scheduled).Error, &blocked)
	require.NoError(t, db.Model(instance).Updates(scheduled).Error)

	// nothing blocks deleting the instance that joined
	require.NoError(t, CheckBlockingAttachedObjectReferences(db, instance))
}

// TestNamespaceOwner_ImmutableOnUpdate covers both update call shapes: the
// namespace a running instance deploys into can't be set or cleared.
func TestNamespaceOwner_ImmutableOnUpdate(t *testing.T) {
	const expectErr = "can only be set when the instance is created"

	t.Run("PATCH that sets an owner is rejected", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		owner := createNamespaceOwner(t, db)
		instance := newTestKubernetesWorkloadInstance()
		require.NoError(t, db.Create(instance).Error)

		err := db.Model(instance).
			Updates(&KubernetesWorkloadInstance{NamespaceKubernetesWorkloadInstanceID: owner.ID}).Error
		require.ErrorContains(t, err, expectErr)
	})

	t.Run("PUT that clears the owner is rejected", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		owner := createNamespaceOwner(t, db)
		instance := newTestKubernetesWorkloadInstance()
		instance.NamespaceKubernetesWorkloadInstanceID = owner.ID
		require.NoError(t, db.Create(instance).Error)

		instance.NamespaceKubernetesWorkloadInstanceID = nil
		require.Error(t, db.Save(instance).Error)
	})

	t.Run("PATCH that leaves the owner out is accepted", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		owner := createNamespaceOwner(t, db)
		instance := newTestKubernetesWorkloadInstance()
		instance.NamespaceKubernetesWorkloadInstanceID = owner.ID
		require.NoError(t, db.Create(instance).Error)

		err := db.Model(instance).
			Updates(&KubernetesWorkloadInstance{Status: util.Ptr("Healthy")}).Error
		require.NoError(t, err)
	})
}

// TestNamespaceOwner_RejectsAManifestWithANamespace covers every write that
// would leave an instance that joined a namespace with a second one.
func TestNamespaceOwner_RejectsAManifestWithANamespace(t *testing.T) {
	const expectErr = "must not include a Namespace"

	// storeDefinition stores a definition with its own namespace
	storeDefinition := func(t *testing.T, db *gorm.DB) *KubernetesWorkloadDefinition {
		t.Helper()
		definition := &KubernetesWorkloadDefinition{
			Definition:   Definition{Name: util.Ptr("with-namespace")},
			YAMLDocument: util.Ptr(namespaceManifest),
		}
		require.NoError(t, db.Create(definition).Error)
		return definition
	}

	// storeJoined stores an instance that joined the namespace of another
	storeJoined := func(t *testing.T, db *gorm.DB) *KubernetesWorkloadInstance {
		t.Helper()
		joined := newTestKubernetesWorkloadInstance()
		joined.Name = util.Ptr("joined")
		joined.NamespaceKubernetesWorkloadInstanceID = createNamespaceOwner(t, db).ID
		require.NoError(t, db.Create(joined).Error)
		return joined
	}

	t.Run("creating an instance that joins", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.NamespaceKubernetesWorkloadInstanceID = createNamespaceOwner(t, db).ID
		instance.KubernetesWorkloadDefinitionID = storeDefinition(t, db).ID
		require.ErrorContains(t, db.Create(instance).Error, expectErr)
	})

	t.Run("creating an instance whose definition does not exist", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		instance := newTestKubernetesWorkloadInstance()
		instance.NamespaceKubernetesWorkloadInstanceID = createNamespaceOwner(t, db).ID
		instance.KubernetesWorkloadDefinitionID = util.Ptr(uint(100))
		require.ErrorContains(t, db.Create(instance).Error, "not found")
	})

	t.Run("adding a namespace to the definition", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		storeJoined(t, db)
		var definition KubernetesWorkloadDefinition
		require.NoError(t, db.First(&definition, 1).Error)

		// a PATCH and a PUT are both refused, and name the instance
		err := db.Model(&definition).Updates(&KubernetesWorkloadDefinition{
			YAMLDocument: util.Ptr(namespaceManifest),
		}).Error
		require.ErrorContains(t, err, expectErr)
		require.ErrorContains(t, err, "joined")
		definition.YAMLDocument = util.Ptr(namespaceManifest)
		require.ErrorContains(t, db.Save(&definition).Error, expectErr)

		// a change that adds no namespace is accepted
		definition.YAMLDocument = util.Ptr(configMapManifest + "data: {}\n")
		require.NoError(t, db.Save(&definition).Error)
	})

	t.Run("a definition with no instance that joined is accepted", func(t *testing.T) {
		db := setupKubernetesWorkloadInstanceDB(t)
		createNamespaceOwner(t, db)
		var definition KubernetesWorkloadDefinition
		require.NoError(t, db.First(&definition, 1).Error)
		require.NoError(t, db.Model(&definition).Updates(&KubernetesWorkloadDefinition{
			YAMLDocument: util.Ptr(namespaceManifest),
		}).Error)
	})
}
