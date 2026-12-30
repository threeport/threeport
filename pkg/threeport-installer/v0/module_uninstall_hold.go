package v0

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/dynamic"
)

const (
	// the keys of the ConfigMap that records an uninstall's progress which say
	// which run of the uninstall holds it, and when that run last said so
	uninstallHolderKey  = "holder"
	uninstallRenewedKey = "renewed"
)

// These are variables so a test need not wait them out.
var (
	// uninstallHoldRenewal is how often a run renews its hold.
	uninstallHoldRenewal = 5 * time.Second

	// uninstallHoldTimeout is how long a hold has to go without being renewed
	// before another run takes it over.
	uninstallHoldTimeout = 20 * time.Second

	// uninstallHoldPoll is how often a run that waits for that looks.
	uninstallHoldPoll = time.Second

	// uninstallHoldRequestTimeout is how long one renewal may take.
	uninstallHoldRequestTimeout = 10 * time.Second
)

// moduleUninstallHold is what keeps two runs of a module's uninstall from
// overlapping.  Only the run whose ID is in the progress ConfigMap may change it,
// and each change is made on the condition that the ID is still there.
//
// A run renews its hold for as long as it lives.  One that was killed can't
// release it, so a hold that isn't renewed can be taken over, and the run that
// had it finds out the next time it tries to record or undo anything.
type moduleUninstallHold struct {
	kubeClient dynamic.Interface
	namespace  string
	module     string

	// The ID of the run, or empty once it has let go.
	id string

	// Held while the ConfigMap is changed.
	mu sync.Mutex

	// Closed to stop the renewals.
	stop chan struct{}
}

// newModuleUninstallHold returns the hold a run is about to take.
func newModuleUninstallHold(kubeClient dynamic.Interface, namespace, module string) *moduleUninstallHold {
	return &moduleUninstallHold{
		kubeClient: kubeClient,
		namespace:  namespace,
		module:     module,
		id:         string(uuid.NewUUID()),
		stop:       make(chan struct{}),
	}
}

// configMaps returns the client for the namespace the progress is recorded in.
func (h *moduleUninstallHold) configMaps() dynamic.ResourceInterface {
	return h.kubeClient.Resource(moduleConfigMapGVR).Namespace(h.namespace)
}

// data returns what a ConfigMap this run holds has.
func (h *moduleUninstallHold) data() map[string]string {
	return map[string]string{
		uninstallHolderKey:  h.id,
		uninstallRenewedKey: time.Now().UTC().Format(time.RFC3339Nano),
	}
}

// take takes over the progress an earlier run left.  It returns
// ErrModuleUninstalling when that run is still going.
//
// Whether it is going is judged by the hold being renewed while this one watches,
// and not by the time recorded, which may be from a machine with another clock.
func (h *moduleUninstallHold) take() error {
	name := moduleUninstallName(h.module)
	running := fmt.Errorf("%w: another uninstall of module %s is running", ErrModuleUninstalling, h.module)
	found, err := readModuleUninstall(h.kubeClient, h.namespace, h.module)
	if err != nil {
		return err
	}
	if found[uninstallHolderKey] != "" {
		fmt.Printf(
			"Info: waiting %s to make sure that no other uninstall of module %s is running\n", uninstallHoldTimeout, h.module,
		)
		for started := time.Now(); time.Since(started) < uninstallHoldTimeout; {
			time.Sleep(uninstallHoldPoll)
			now, err := readModuleUninstall(h.kubeClient, h.namespace, h.module)
			if err != nil {
				return err
			}
			if now == nil {
				break
			}
			if now[uninstallHolderKey] != found[uninstallHolderKey] || now[uninstallRenewedKey] != found[uninstallRenewedKey] {
				return running
			}
		}
	}

	// of several runs that waited, one gets it
	_, err = h.patch(found, h.data())
	if err == nil {
		return nil
	}
	now, readErr := readModuleUninstall(h.kubeClient, h.namespace, h.module)
	switch {
	case readErr != nil:
		return errors.Join(err, readErr)
	case now == nil:
		return fmt.Errorf(
			"%w: another uninstall of module %s just ended, run this one again if the module is still installed",
			ErrModuleUninstalling, h.module,
		)
	case now[uninstallHolderKey] != found[uninstallHolderKey] || now[uninstallRenewedKey] != found[uninstallRenewedKey]:
		return running
	}

	return fmt.Errorf("failed to take over uninstall progress %s: %w", name, err)
}

// patch sets keys of the ConfigMap, if its holder is still as expected.
func (h *moduleUninstallHold) patch(expected, set map[string]string) (*unstructured.Unstructured, error) {
	type operation struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value string `json:"value"`
	}
	var operations []operation
	for _, key := range []string{uninstallHolderKey, uninstallRenewedKey} {
		if value, found := expected[key]; found {
			operations = append(operations, operation{"test", "/data/" + key, value})
		}
	}
	for key, value := range set {
		operations = append(operations, operation{"add", "/data/" + key, value})
	}
	patch, err := json.Marshal(operations)
	if err != nil {
		return nil, fmt.Errorf("failed to encode uninstall progress: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), uninstallHoldRequestTimeout)
	defer cancel()

	return h.configMaps().Patch(
		ctx, moduleUninstallName(h.module), types.JSONPatchType, patch, metav1.PatchOptions{},
	)
}

// record renews the hold and sets keys of the ConfigMap with it.  It returns
// ErrModuleUninstalling when another run has taken over.
func (h *moduleUninstallHold) record(set map[string]string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.recordLocked(set)

	return err
}

// recordLocked is record with the lock held.
func (h *moduleUninstallHold) recordLocked(set map[string]string) (*unstructured.Unstructured, error) {
	data := h.data()
	for key, value := range set {
		data[key] = value
	}
	updated, err := h.patch(map[string]string{uninstallHolderKey: h.id}, data)
	if err == nil {
		return updated, nil
	}
	if now, readErr := readModuleUninstall(h.kubeClient, h.namespace, h.module); readErr == nil &&
		now[uninstallHolderKey] != h.id {
		return nil, h.lost()
	}

	return nil, fmt.Errorf("failed to record uninstall progress %s: %w", moduleUninstallName(h.module), err)
}

// lost returns the error of a run that another one has taken over from.
func (h *moduleUninstallHold) lost() error {
	return fmt.Errorf("%w: another uninstall of module %s took over from this one", ErrModuleUninstalling, h.module)
}

// keep renews the hold until the run lets go of it.  A renewal that fails is left
// to the next one, and to the run, which checks its hold as it goes.
func (h *moduleUninstallHold) keep() {
	ticker := time.NewTicker(uninstallHoldRenewal)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-h.stop:
				return
			case <-ticker.C:
				h.mu.Lock()
				if h.id != "" {
					_, _ = h.patch(map[string]string{uninstallHolderKey: h.id}, h.data())
				}
				h.mu.Unlock()
			}
		}
	}()
}

// remove deletes the ConfigMap, if this run still holds it.
func (h *moduleUninstallHold) remove() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	held, err := h.recordLocked(nil)
	if err != nil {
		return err
	}

	// nothing may have changed it since
	options := metav1.DeleteOptions{}
	if version := held.GetResourceVersion(); version != "" {
		options.Preconditions = &metav1.Preconditions{ResourceVersion: &version}
	}
	name := moduleUninstallName(h.module)
	err = h.configMaps().Delete(context.Background(), name, options)
	if k8serrors.IsConflict(err) {
		return h.lost()
	}
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete uninstall progress %s: %w", name, err)
	}
	h.id = ""

	return nil
}

// release lets go of the hold, so the uninstall can be run again without waiting.
// A failure leaves the hold to be taken over once it isn't renewed.
func (h *moduleUninstallHold) release() {
	close(h.stop)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.id != "" {
		_, _ = h.patch(map[string]string{uninstallHolderKey: h.id}, map[string]string{uninstallHolderKey: ""})
		h.id = ""
	}
}
