package kubernetesruntime

import (
	"errors"
	"testing"

	"github.com/go-logr/logr"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestMarkRuntimeInstanceUnreconciled marks a reconciled runtime once and
// leaves one that is already unreconciled alone.
func TestMarkRuntimeInstanceUnreconciled(t *testing.T) {
	log := logr.Discard()

	// a reconciled runtime is written back as not reconciled
	var updates []*v0.KubernetesRuntimeInstance
	record := func(u *v0.KubernetesRuntimeInstance) error {
		updates = append(updates, u)
		return nil
	}
	runtime := &v0.KubernetesRuntimeInstance{
		Common:         v0.Common{ID: util.Ptr(uint(7))},
		Reconciliation: v0.Reconciliation{Reconciled: util.Ptr(true)},
	}
	markRuntimeInstanceUnreconciled(runtime, record, &log)
	if len(updates) != 1 {
		t.Fatalf("writes = %d, want 1", len(updates))
	}
	if *updates[0].ID != 7 || updates[0].Reconciled == nil || *updates[0].Reconciled {
		t.Fatalf("update = %+v, want ID 7 with Reconciled false", updates[0])
	}

	// a runtime that is not reconciled needs no write, nil or false
	for _, reconciled := range []*bool{nil, util.Ptr(false)} {
		updates = nil
		runtime.Reconciled = reconciled
		markRuntimeInstanceUnreconciled(runtime, record, &log)
		if len(updates) != 0 {
			t.Fatalf("wrote %d updates for Reconciled=%v", len(updates), reconciled)
		}
	}

	// a failed write is logged, not raised
	runtime.Reconciled = util.Ptr(true)
	markRuntimeInstanceUnreconciled(
		runtime,
		func(*v0.KubernetesRuntimeInstance) error { return errors.New("api down") },
		&log,
	)
}
