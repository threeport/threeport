package v0

import (
	"testing"

	"github.com/stretchr/testify/require"

	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestKubernetesWorkloadDiffBeforeCreate_RejectsAnEmptySubject covers a diff with nothing to compare.
func TestKubernetesWorkloadDiffBeforeCreate_RejectsAnEmptySubject(t *testing.T) {
	// a runtime alone does not say what to compare
	diff := &KubernetesWorkloadDiff{
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
	}

	// create rejects it
	err := diff.beforeCreate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeCreate_RejectsADocumentWithoutAnInstance covers a document and no instance.
func TestKubernetesWorkloadDiffBeforeCreate_RejectsADocumentWithoutAnInstance(t *testing.T) {
	// the document names no workload instance
	diff := &KubernetesWorkloadDiff{
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
		YAMLDocument:                util.Ptr("kind: ConfigMap"),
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
		KubernetesRuntimeInstanceID:  util.Ptr(uint(1)),
		KubernetesWorkloadInstanceID: util.Ptr(uint(2)),
	}

	// create accepts it
	require.NoError(t, diff.beforeCreate(nil))
}

// TestKubernetesWorkloadDiffBeforeUpdate_RejectsAnEmptySubject covers an update that clears both subjects.
func TestKubernetesWorkloadDiffBeforeUpdate_RejectsAnEmptySubject(t *testing.T) {
	// a runtime alone does not say what to compare
	diff := &KubernetesWorkloadDiff{
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
	}

	// update rejects it
	err := diff.beforeUpdate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "KubernetesWorkloadInstanceID must be set")
}

// TestKubernetesWorkloadDiffBeforeUpdate_RejectsADocumentWithoutAnInstance covers an update that clears the instance.
func TestKubernetesWorkloadDiffBeforeUpdate_RejectsADocumentWithoutAnInstance(t *testing.T) {
	// the document names no workload instance
	diff := &KubernetesWorkloadDiff{
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
		YAMLDocument:                util.Ptr("kind: ConfigMap"),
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
		KubernetesRuntimeInstanceID:  util.Ptr(uint(1)),
		KubernetesWorkloadInstanceID: util.Ptr(uint(2)),
	}

	// update accepts it
	require.NoError(t, diff.beforeUpdate(nil))
}
