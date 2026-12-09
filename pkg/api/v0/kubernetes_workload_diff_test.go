package v0

import (
	"testing"

	"github.com/stretchr/testify/require"
	sqlite "gorm.io/driver/sqlite"
	gorm "gorm.io/gorm"

	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestKubernetesWorkloadDiffBeforeCreate_RejectsAnEmptySubject covers a diff with nothing to compare.
func TestKubernetesWorkloadDiffBeforeCreate_RejectsAnEmptySubject(t *testing.T) {
	// a runtime alone does not say what to compare
	diff := &KubernetesWorkloadDiff{}

	// create rejects it
	err := diff.beforeCreate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeCreate_RejectsADocumentWithoutAnInstance covers a document and no instance.
func TestKubernetesWorkloadDiffBeforeCreate_RejectsADocumentWithoutAnInstance(t *testing.T) {
	// the document names no workload instance
	diff := &KubernetesWorkloadDiff{
		YAMLDocument: util.Ptr("kind: ConfigMap"),
	}

	// create rejects it
	err := diff.beforeCreate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeCreate_AcceptsAnInstance covers a stored instance.
func TestKubernetesWorkloadDiffBeforeCreate_AcceptsAnInstance(t *testing.T) {
	// the instance identifies the live objects
	diff := &KubernetesWorkloadDiff{
		KubernetesWorkloadInstanceID: util.Ptr(uint(2)),
	}

	// create accepts it
	require.NoError(t, diff.beforeCreate(nil))
}

// TestKubernetesWorkloadDiffBeforeUpdate_RejectsAnEmptySubject covers an update that clears both subjects.
func TestKubernetesWorkloadDiffBeforeUpdate_RejectsAnEmptySubject(t *testing.T) {
	// a runtime alone does not say what to compare
	diff := &KubernetesWorkloadDiff{}

	// update rejects it
	err := diff.beforeUpdate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeUpdate_RejectsADocumentWithoutAnInstance covers an update that clears the instance.
func TestKubernetesWorkloadDiffBeforeUpdate_RejectsADocumentWithoutAnInstance(t *testing.T) {
	// the document names no workload instance
	diff := &KubernetesWorkloadDiff{
		YAMLDocument: util.Ptr("kind: ConfigMap"),
	}

	// update rejects it
	err := diff.beforeUpdate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeUpdate_AcceptsAnInstance covers an update that keeps an instance.
func TestKubernetesWorkloadDiffBeforeUpdate_AcceptsAnInstance(t *testing.T) {
	// the instance identifies the live objects
	diff := &KubernetesWorkloadDiff{
		KubernetesWorkloadInstanceID: util.Ptr(uint(2)),
	}

	// update accepts it
	require.NoError(t, diff.beforeUpdate(nil))
}

// openWorkloadDiffDB returns sqlite with the workload diff table.
func openWorkloadDiffDB(t *testing.T) *gorm.DB {
	t.Helper()

	// open sqlite with the diff table and the reference table updates consult
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&KubernetesWorkloadDiff{}, &AttachedObjectReference{}))
	return db
}

// storedWorkloadDiff inserts one completed workload diff.
func storedWorkloadDiff(t *testing.T, db *gorm.DB) *KubernetesWorkloadDiff {
	t.Helper()

	// store a completed comparison
	diff := &KubernetesWorkloadDiff{
		Reconciliation:               Reconciliation{Reconciled: util.Ptr(true)},
		Name:                         util.Ptr("proposal"),
		KubernetesWorkloadInstanceID: util.Ptr(uint(2)),
		YAMLDocument:                 util.Ptr("kind: ConfigMap"),
		Diff:                         util.Ptr("unchanged"),
	}
	require.NoError(t, db.Create(diff).Error)
	return diff
}

// reloadWorkloadDiff reads the stored row back after an update.
func reloadWorkloadDiff(t *testing.T, db *gorm.DB, id uint) KubernetesWorkloadDiff {
	t.Helper()

	// read the row the update left
	var stored KubernetesWorkloadDiff
	require.NoError(t, db.First(&stored, id).Error)
	return stored
}

// TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionWhenTheManifestChanges covers a new manifest.
func TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionWhenTheManifestChanges(t *testing.T) {
	// store a completed comparison
	db := openWorkloadDiffDB(t)
	diff := storedWorkloadDiff(t, db)

	// replace the manifest
	updated := *diff
	updated.YAMLDocument = util.Ptr("kind: Secret")
	require.NoError(t, db.Save(&updated).Error)

	// completion is clear and the comparison text remains
	stored := reloadWorkloadDiff(t, db, *diff.ID)
	require.NotNil(t, stored.Reconciled)
	require.False(t, *stored.Reconciled)
	require.Equal(t, "unchanged", *stored.Diff)
}

// TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionWhenTheInstanceChanges covers another instance.
func TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionWhenTheInstanceChanges(t *testing.T) {
	// store a completed comparison
	db := openWorkloadDiffDB(t)
	diff := storedWorkloadDiff(t, db)

	// replace the instance
	updated := *diff
	updated.KubernetesWorkloadInstanceID = util.Ptr(uint(9))
	require.NoError(t, db.Save(&updated).Error)

	// completion is clear and the comparison text remains
	stored := reloadWorkloadDiff(t, db, *diff.ID)
	require.NotNil(t, stored.Reconciled)
	require.False(t, *stored.Reconciled)
	require.Equal(t, "unchanged", *stored.Diff)
}

// TestKubernetesWorkloadDiffBeforeUpdate_KeepsCompletionWhenTheNameChanges covers a rename.
func TestKubernetesWorkloadDiffBeforeUpdate_KeepsCompletionWhenTheNameChanges(t *testing.T) {
	// store a completed comparison
	db := openWorkloadDiffDB(t)
	diff := storedWorkloadDiff(t, db)

	// replace the name
	updated := *diff
	updated.Name = util.Ptr("renamed")
	require.NoError(t, db.Save(&updated).Error)

	// completion and the comparison text remain
	stored := reloadWorkloadDiff(t, db, *diff.ID)
	require.NotNil(t, stored.Reconciled)
	require.True(t, *stored.Reconciled)
	require.Equal(t, "unchanged", *stored.Diff)
}

// TestKubernetesWorkloadDiffBeforeUpdate_KeepsCompletionWhenTheComparisonIsStored covers a reconciler write.
func TestKubernetesWorkloadDiffBeforeUpdate_KeepsCompletionWhenTheComparisonIsStored(t *testing.T) {
	// store a completed comparison
	db := openWorkloadDiffDB(t)
	diff := storedWorkloadDiff(t, db)

	// store a new comparison and mark it complete
	require.NoError(t, db.Model(diff).Updates(&KubernetesWorkloadDiff{
		Reconciliation: Reconciliation{Reconciled: util.Ptr(true)},
		Diff:           util.Ptr("live"),
	}).Error)

	// completion stays set and the new comparison is stored
	stored := reloadWorkloadDiff(t, db, *diff.ID)
	require.NotNil(t, stored.Reconciled)
	require.True(t, *stored.Reconciled)
	require.Equal(t, "live", *stored.Diff)
}

// TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionOnAPartialManifestChange covers a manifest patch.
func TestKubernetesWorkloadDiffBeforeUpdate_ClearsCompletionOnAPartialManifestChange(t *testing.T) {
	// store a completed comparison
	db := openWorkloadDiffDB(t)
	diff := storedWorkloadDiff(t, db)

	// patch the manifest
	require.NoError(t, db.Model(diff).Updates(&KubernetesWorkloadDiff{
		YAMLDocument: util.Ptr("kind: Secret"),
	}).Error)

	// completion is clear and the comparison text remains
	stored := reloadWorkloadDiff(t, db, *diff.ID)
	require.NotNil(t, stored.Reconciled)
	require.False(t, *stored.Reconciled)
	require.Equal(t, "unchanged", *stored.Diff)
}
