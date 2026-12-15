package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"gorm.io/datatypes"

	notif "github.com/threeport/threeport/internal/gcp/notif"
	"github.com/threeport/threeport/internal/networkcidr"
	"github.com/threeport/threeport/internal/provider"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	gcpauth "github.com/threeport/threeport/pkg/auth/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	encryption "github.com/threeport/threeport/pkg/encryption/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	notifications "github.com/threeport/threeport/pkg/notifications/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// gkeLifecycle implements provider.InfraLifecycleProvider for GCP GKE
// runtime instances.
type gkeLifecycle struct {
	r          *controller.Reconciler
	instanceID uint
	instance   *v0.GcpGkeKubernetesRuntimeInstance
	log        *logr.Logger

	// createReady asks GCP whether the create ran to its last step.  It is a
	// field so a test can stand in for GCP.
	createReady func(latest *v0.GcpGkeKubernetesRuntimeInstance) (bool, error)

	// kubeConnection reads how the cluster's Kubernetes API is reached.  It is
	// a field so a test can stand in for GCP.
	kubeConnection func(infra *provider.KubernetesRuntimeInfraGKE) (*kube.KubeConnectionInfo, error)
}

// newGkeLifecycleProvider constructs an InfraLifecycleProvider for GKE.
func newGkeLifecycleProvider(
	r *controller.Reconciler,
	instance *v0.GcpGkeKubernetesRuntimeInstance,
	log *logr.Logger,
) *gkeLifecycle {
	g := &gkeLifecycle{
		r:          r,
		instanceID: *instance.ID,
		instance:   instance,
		log:        log,
	}
	g.createReady = g.cloudCreateReady
	g.kubeConnection = (*provider.KubernetesRuntimeInfraGKE).GetConnection

	return g
}

// GetReconciliation fetches the latest reconciliation state from the API.
func (g *gkeLifecycle) GetReconciliation() (*provider.ReconciliationSnapshot, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		g.instanceID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest GKE instance: %w", err)
	}
	creationFailed := false
	if latest.CreationFailed != nil {
		creationFailed = *latest.CreationFailed
	}
	return &provider.ReconciliationSnapshot{
		CreationAcknowledged: latest.CreationAcknowledged,
		CreationConfirmed:    latest.CreationConfirmed,
		CreationFailed:       creationFailed,
		DeletionScheduled:    latest.DeletionScheduled,
		DeletionAcknowledged: latest.DeletionAcknowledged,
		DeletionConfirmed:    latest.DeletionConfirmed,
		ResourceInventory:    latest.ResourceInventory,

		AbandonInfrastructure: latest.AbandonInfrastructure != nil && *latest.AbandonInfrastructure,
	}, nil
}

// BuildInfra constructs the GKE infrastructure provider from API objects.
func (g *gkeLifecycle) BuildInfra() (provider.InfraProvider, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		g.instanceID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get GKE instance for infra build: %w", err)
	}
	return g.buildInfraFrom(latest)
}

// buildInfraFrom builds the infra from an instance the caller already has, so a
// caller that just fetched it does not fetch it again.
func (g *gkeLifecycle) buildInfraFrom(
	latest *v0.GcpGkeKubernetesRuntimeInstance,
) (*provider.KubernetesRuntimeInfraGKE, error) {
	def, err := client.GetGcpGkeKubernetesRuntimeDefinitionByID(
		g.r.APIClient,
		g.r.APIServer,
		*latest.GcpGkeKubernetesRuntimeDefinitionID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get GKE definition: %w", err)
	}
	infra, err := buildGkeInfra(g.r, latest, def, g.log)
	if err != nil {
		return nil, err
	}
	if infra.NetworkCidr, err = networkcidr.ClusterNetworkCidr(
		g.r.APIClient, g.r.APIServer, latest.KubernetesRuntimeInstanceID, latest.Reconciliation, latest.ResourceInventory,
	); err != nil {
		return nil, fmt.Errorf("failed to get the GKE cluster's network range: %w", err)
	}

	return infra, nil
}

// IsCreateComplete reports whether the whole create finished, not just the
// Pulumi stack.
//
// Stack state is streamed to ResourceInventory within seconds of the stack
// being created, so a non-empty inventory only says that provisioning started.
// Confirming on it reads the connection info of a cluster that has no endpoint
// yet, and the confirmation is never revisited.  GCP is asked instead whether
// the cluster and node pools are running and the Workload Identity binding, the
// last step of the create, is in place.
func (g *gkeLifecycle) IsCreateComplete() (bool, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		g.instanceID,
	)
	if err != nil {
		return false, fmt.Errorf("failed to check GKE creation status: %w", err)
	}
	if !provider.HasInventory(latest.ResourceInventory) {
		return false, nil
	}

	return g.createReady(latest)
}

// cloudCreateReady asks GCP whether the create ran to its last step.
func (g *gkeLifecycle) cloudCreateReady(latest *v0.GcpGkeKubernetesRuntimeInstance) (bool, error) {
	infra, err := g.buildInfraFrom(latest)
	if err != nil {
		return false, fmt.Errorf("failed to build infra to check GKE creation status: %w", err)
	}

	complete, err := infra.CreateComplete()
	if err != nil {
		return false, fmt.Errorf("failed to check whether the GKE create finished: %w", err)
	}

	return complete, nil
}

// OnCreateConfirmed gets connection info and updates the kubernetes runtime instance.
func (g *gkeLifecycle) OnCreateConfirmed(infra provider.InfraProvider) error {
	infraGKE := infra.(*provider.KubernetesRuntimeInfraGKE)
	kubeConnectionInfo, err := infraGKE.GetConnection()
	if err != nil {
		return fmt.Errorf("failed to get Kubernetes API connection info: %w", err)
	}

	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		g.instanceID,
	)
	if err != nil {
		return fmt.Errorf("failed to get GKE instance for connection update: %w", err)
	}
	kubernetesRuntimeInstance, err := client.GetKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		*latest.KubernetesRuntimeInstanceID,
	)
	if err != nil {
		return fmt.Errorf("failed to get kubernetes runtime instance: %w", err)
	}

	// record the addresses the cluster's outbound traffic comes from, which
	// clusters this one may come to manage as a control plane host admit
	egressCidrs, err := provider.EgressCidrsFromState(latest.ResourceInventory)
	if err != nil {
		return fmt.Errorf("failed to read the cluster's egress addresses: %w", err)
	}
	if len(egressCidrs) > 0 {
		kubernetesRuntimeInstance.EgressCidrs = provider.EgressCidrsJSON(egressCidrs)
	}

	kubeRuntimeReconciled := false
	kubernetesRuntimeInstance.APIEndpoint = &kubeConnectionInfo.APIEndpoint
	kubernetesRuntimeInstance.CACertificate = &kubeConnectionInfo.CACertificate
	kubernetesRuntimeInstance.ConnectionToken = &kubeConnectionInfo.Token
	kubernetesRuntimeInstance.ConnectionTokenExpiration = &kubeConnectionInfo.TokenExpiration
	kubernetesRuntimeInstance.Reconciled = &kubeRuntimeReconciled
	if _, err = client.UpdateKubernetesRuntimeInstance(
		g.r.APIClient,
		g.r.APIServer,
		kubernetesRuntimeInstance,
	); err != nil {
		return fmt.Errorf("failed to update kubernetes runtime instance with kube connection info: %w", err)
	}

	return g.recordAppliedSettings(infraGKE)
}

// gkeLifecycle applies its definition's secrets encryption, boot disk,
// Secure Boot, intranode visibility and Kubernetes API access to a cluster
// that doesn't run them.
var _ provider.SettingsLifecycleProvider = (*gkeLifecycle)(nil)

// recordAppliedSettings records on the instance the secrets encryption,
// boot disk, Secure Boot, intranode visibility and Kubernetes API access its
// cluster runs once the program infra was built with has been applied.
func (g *gkeLifecycle) recordAppliedSettings(infra *provider.KubernetesRuntimeInfraGKE) error {
	applied := infra.AppliedSettings()
	// an empty list is recorded as one, so that clearing the blocks is
	// written and not skipped as an unset field
	allowedCidrs := applied.AllowedCidrs
	if allowedCidrs == nil {
		allowedCidrs = []string{}
	}
	// a slice of strings always marshals
	allowedCidrsJSON, _ := json.Marshal(allowedCidrs)
	allowedCidrsRaw := datatypes.JSON(allowedCidrsJSON)
	update := v0.GcpGkeKubernetesRuntimeInstance{
		Common:               v0.Common{ID: &g.instanceID},
		SecretsEncryptionKey: &applied.SecretsEncryptionKey,
		BootDiskType:         &applied.BootDiskType,
		BootDiskSizeGb:       &applied.BootDiskSizeGb,
		BootDiskKmsKey:       &applied.BootDiskKmsKey,
		SecureBoot:           &applied.SecureBoot,
		IntranodeVisibility:  &applied.IntranodeVisibility,
		PrivateApi:           &applied.PrivateApi,
		AllowedCidrs:         &allowedCidrsRaw,
	}
	if _, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update); err != nil {
		return fmt.Errorf("failed to record the settings the cluster runs: %w", err)
	}

	return nil
}

// PendingSettings returns the names of the secrets encryption, boot disk,
// Secure Boot, intranode visibility and Kubernetes API access settings the
// instance's definition asks for that its cluster doesn't run.
func (g *gkeLifecycle) PendingSettings() ([]string, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(g.r.APIClient, g.r.APIServer, g.instanceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest GKE instance: %w", err)
	}
	definition, err := client.GetGcpGkeKubernetesRuntimeDefinitionByID(g.r.APIClient, g.r.APIServer, *latest.GcpGkeKubernetesRuntimeDefinitionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get GKE definition: %w", err)
	}

	return v0.GkePendingSettings(definition, latest), nil
}

// SaveCreateOutputs saves the final Pulumi state.
func (g *gkeLifecycle) SaveCreateOutputs(_ provider.InfraProvider, state *datatypes.JSON) error {
	updatedInstance := v0.GcpGkeKubernetesRuntimeInstance{
		Common:            v0.Common{ID: &g.instanceID},
		ResourceInventory: state,
	}
	if _, err := client.UpdateGcpGkeKubernetesRuntimeInstance(
		g.r.APIClient,
		g.r.APIServer,
		&updatedInstance,
	); err != nil {
		return fmt.Errorf("failed to update GKE instance with resource inventory: %w", err)
	}
	return nil
}

// OnDeleteConfirmed triggers deletion of the parent KubernetesRuntimeInstance
// if it has not already been scheduled for deletion.  This handles the case
// where a GcpGkeKubernetesRuntimeInstance is deleted directly (not via the
// KRI deletion flow), leaving the parent KRI orphaned.  In the normal KRI
// deletion flow the parent is already hard-deleted by the time this runs, so
// a not-found response is treated as a no-op.
func (g *gkeLifecycle) OnDeleteConfirmed(_ provider.InfraProvider) error {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		g.instanceID,
	)
	if err != nil {
		return fmt.Errorf("failed to get GKE instance for parent KRI cleanup: %w", err)
	}

	kri, err := client.GetKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		*latest.KubernetesRuntimeInstanceID,
	)
	if err != nil {
		if errors.Is(err, client_lib.ErrObjectNotFound) {
			// KRI already deleted - normal flow where KRI deletion completes
			// before the GKE cluster destroy finishes
			return nil
		}
		return fmt.Errorf("failed to get parent KRI: %w", err)
	}

	if kri.DeletionScheduled != nil {
		// deletion already in progress via the normal KRI flow
		return nil
	}

	if _, err = client.DeleteKubernetesRuntimeInstance(
		g.r.APIClient,
		g.r.APIServer,
		*kri.ID,
	); err != nil {
		return fmt.Errorf("failed to trigger parent KRI deletion: %w", err)
	}

	return nil
}

// AckCreation sets CreationAcknowledged and clears CreationFailed.
func (g *gkeLifecycle) AckCreation() error {
	ackTimestamp := time.Now().UTC()
	creationFailed := false
	ackUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			CreationAcknowledged: &ackTimestamp,
			CreationFailed:       &creationFailed,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &ackUpdate)
	return err
}

// RefreshCreationAck updates CreationAcknowledged to prevent stale detection.
func (g *gkeLifecycle) RefreshCreationAck() error {
	refreshTimestamp := time.Now().UTC()
	ackUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			CreationAcknowledged: &refreshTimestamp,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &ackUpdate)
	return err
}

// SetCreationFailed marks CreationFailed=true in the API.
func (g *gkeLifecycle) SetCreationFailed() error {
	creationFailed := true
	failedUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			CreationFailed: &creationFailed,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &failedUpdate)
	return err
}

// ConfirmCreation sets CreationConfirmed and Reconciled=true.
func (g *gkeLifecycle) ConfirmCreation() error {
	reconciled := true
	timestamp := time.Now().UTC()
	confirmedUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			Reconciled:        &reconciled,
			CreationConfirmed: &timestamp,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &confirmedUpdate)
	return err
}

// AckDeletion sets DeletionAcknowledged in the API.
func (g *gkeLifecycle) AckDeletion() error {
	timestamp := time.Now().UTC()
	ackUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			DeletionAcknowledged: &timestamp,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &ackUpdate)
	return err
}

// RefreshDeletionAck updates DeletionAcknowledged to prevent stale detection.
func (g *gkeLifecycle) RefreshDeletionAck() error {
	refreshTimestamp := time.Now().UTC()
	ackUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			DeletionAcknowledged: &refreshTimestamp,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &ackUpdate)
	return err
}

// ConfirmDeletion sets DeletionConfirmed in the API.
func (g *gkeLifecycle) ConfirmDeletion() error {
	timestamp := time.Now().UTC()
	confirmedUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common: v0.Common{ID: &g.instanceID},
		Reconciliation: v0.Reconciliation{
			DeletionConfirmed: &timestamp,
		},
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &confirmedUpdate)
	return err
}

// SaveState persists intermediate Pulumi state to the API.
func (g *gkeLifecycle) SaveState(state *datatypes.JSON) error {
	stateUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common:            v0.Common{ID: &g.instanceID},
		ResourceInventory: state,
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &stateUpdate)
	return err
}

// ClearInventory sets ResourceInventory to "{}" to signal destroy complete.
func (g *gkeLifecycle) ClearInventory() error {
	emptyInventory := datatypes.JSON([]byte("{}"))
	clearedUpdate := v0.GcpGkeKubernetesRuntimeInstance{
		Common:            v0.Common{ID: &g.instanceID},
		ResourceInventory: &emptyInventory,
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &clearedUpdate)
	return err
}

// RecordWarning records a Warning event against the instance.
func (g *gkeLifecycle) RecordWarning(reason, note string) error {
	// a nil Recorder interface and a nil pointer inside one are both "none"
	if g.r == nil || g.r.EventsRecorder == nil {
		return provider.RecordWarningEvent(nil, g.instanceID, "", reason, note)
	}

	return provider.RecordWarningEvent(
		g.r.EventsRecorder,
		g.instanceID,
		new(v0.GcpGkeKubernetesRuntimeInstance).GetFullyQualifiedType(),
		reason,
		note,
	)
}

// GetUpgrade fetches the instance's upgrade state from the API.
func (g *gkeLifecycle) GetUpgrade() (*provider.UpgradeSnapshot, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(g.r.APIClient, g.r.APIServer, g.instanceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest GKE instance: %w", err)
	}

	return &provider.UpgradeSnapshot{
		RecordedVersion: util.DerefString(latest.KubernetesVersion),
		Acknowledged:    latest.UpgradeAcknowledged,
		Upgrading:       latest.Upgrading != nil && *latest.Upgrading,
		Failed:          latest.UpgradeFailed != nil && *latest.UpgradeFailed,
		Refused:         latest.UpgradeRefused != nil && *latest.UpgradeRefused,
		Status:          util.DerefString(latest.UpgradeStatus),
	}, nil
}

// GetUpgradeTarget fetches the version the instance's definition asks for.
func (g *gkeLifecycle) GetUpgradeTarget() (string, error) {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(g.r.APIClient, g.r.APIServer, g.instanceID)
	if err != nil {
		return "", fmt.Errorf("failed to get latest GKE instance: %w", err)
	}
	definition, err := client.GetGcpGkeKubernetesRuntimeDefinitionByID(g.r.APIClient, g.r.APIServer, *latest.GcpGkeKubernetesRuntimeDefinitionID)
	if err != nil {
		return "", fmt.Errorf("failed to get GKE definition: %w", err)
	}

	return v0.KubernetesVersionOrDefault(definition.KubernetesVersion), nil
}

// RecordUpgradeStatus records the version the cluster runs and what the
// controller found.
func (g *gkeLifecycle) RecordUpgradeStatus(version, status string) error {
	update := v0.GcpGkeKubernetesRuntimeInstance{
		Common:        v0.Common{ID: &g.instanceID},
		UpgradeStatus: &status,
	}
	if version != "" {
		update.KubernetesVersion = &version
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update)
	return err
}

// AckUpgrade records that an upgrade started.
func (g *gkeLifecycle) AckUpgrade(status string) error {
	timestamp := time.Now().UTC()
	update := v0.GcpGkeKubernetesRuntimeInstance{
		Common:              v0.Common{ID: &g.instanceID},
		UpgradeAcknowledged: &timestamp,
		Upgrading:           util.Ptr(true),
		UpgradeFailed:       util.Ptr(false),
		UpgradeRefused:      util.Ptr(false),
		UpgradeStatus:       &status,
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update)
	return err
}

// RefreshUpgradeAck updates UpgradeAcknowledged to prevent stale detection.
func (g *gkeLifecycle) RefreshUpgradeAck() error {
	timestamp := time.Now().UTC()
	update := v0.GcpGkeKubernetesRuntimeInstance{
		Common:              v0.Common{ID: &g.instanceID},
		UpgradeAcknowledged: &timestamp,
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update)
	return err
}

// FinishUpgrade records how an upgrade ended.
func (g *gkeLifecycle) FinishUpgrade(outcome provider.UpgradeOutcome) error {
	update := v0.GcpGkeKubernetesRuntimeInstance{
		Common:         v0.Common{ID: &g.instanceID},
		Upgrading:      util.Ptr(false),
		UpgradeFailed:  util.Ptr(outcome.Failed),
		UpgradeRefused: util.Ptr(outcome.Refused),
		UpgradeStatus:  &outcome.Status,
	}
	if outcome.Version != "" {
		update.KubernetesVersion = &outcome.Version
	}
	_, err := client.UpdateGcpGkeKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update)
	return err
}

// OnUpgraded has nothing to do: GKE upgrades the nodes, and Threeport runs no
// component whose version follows the cluster's.
func (g *gkeLifecycle) OnUpgraded(_ provider.InfraProvider) error {
	return nil
}

// OnSettingsApplied records the settings an upgrade step applied, and
// refreshes the address and CA certificate the kubernetes runtime instance
// reaches the cluster with, which a step that made its Kubernetes API private
// or public changed.
func (g *gkeLifecycle) OnSettingsApplied(infra provider.InfraProvider) error {
	infraGKE, ok := infra.(*provider.KubernetesRuntimeInfraGKE)
	if !ok {
		return fmt.Errorf("cannot record the settings %T applied", infra)
	}
	// the connection is refreshed before the settings are recorded, so that
	// a refresh that fails leaves them pending and the step runs again
	if err := g.refreshKubeConnection(infraGKE); err != nil {
		return err
	}

	return g.recordAppliedSettings(infraGKE)
}

// refreshKubeConnection sets the kubernetes runtime instance's APIEndpoint
// and CACertificate to those the cluster is reached at now: the DNS endpoint,
// with no CA, for a cluster with no public IP endpoint, and the IP endpoint
// with the cluster's CA for one that has.  It writes only when either
// differs.  The connection token is left alone, since GKE callers mint their
// own with each request.
func (g *gkeLifecycle) refreshKubeConnection(infra *provider.KubernetesRuntimeInfraGKE) error {
	kubeConnectionInfo, err := g.kubeConnection(infra)
	if err != nil {
		return fmt.Errorf("failed to get Kubernetes API connection info: %w", err)
	}
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(g.r.APIClient, g.r.APIServer, g.instanceID)
	if err != nil {
		return fmt.Errorf("failed to get GKE instance for connection update: %w", err)
	}
	kubernetesRuntimeInstance, err := client.GetKubernetesRuntimeInstanceByID(
		g.r.APIClient,
		g.r.APIServer,
		*latest.KubernetesRuntimeInstanceID,
	)
	if err != nil {
		return fmt.Errorf("failed to get kubernetes runtime instance: %w", err)
	}

	// a CA recorded as unset is written as "": a reader of the connection
	// dereferences it, and "" is how a public CA's certificate, as the DNS
	// endpoint's is, is verified
	if kubernetesRuntimeInstance.APIEndpoint != nil && *kubernetesRuntimeInstance.APIEndpoint == kubeConnectionInfo.APIEndpoint &&
		kubernetesRuntimeInstance.CACertificate != nil && *kubernetesRuntimeInstance.CACertificate == kubeConnectionInfo.CACertificate {
		return nil
	}
	update := v0.KubernetesRuntimeInstance{
		Common:        v0.Common{ID: kubernetesRuntimeInstance.ID},
		APIEndpoint:   &kubeConnectionInfo.APIEndpoint,
		CACertificate: &kubeConnectionInfo.CACertificate,
	}
	if _, err := client.UpdateKubernetesRuntimeInstance(g.r.APIClient, g.r.APIServer, &update); err != nil {
		return fmt.Errorf("failed to update kubernetes runtime instance with kube connection info: %w", err)
	}

	return nil
}

// PublishCreateNotification publishes a NATS notification for creation.
func (g *gkeLifecycle) PublishCreateNotification() error {
	notifPayload, err := g.instance.NotificationPayload(
		notifications.NotificationOperationCreated,
		false,
		time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("failed to create notification payload: %w", err)
	}
	if _, err = g.r.JetStreamContext.Publish(
		notif.GcpGkeKubernetesRuntimeInstanceCreateSubject,
		*notifPayload,
	); err != nil {
		return fmt.Errorf("failed to publish create notification: %w", err)
	}
	return nil
}

// PublishDeleteNotification publishes a NATS notification for deletion.
func (g *gkeLifecycle) PublishDeleteNotification() error {
	notifPayload, err := g.instance.NotificationPayload(
		notifications.NotificationOperationDeleted,
		false,
		time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("failed to create notification payload: %w", err)
	}
	if _, err = g.r.JetStreamContext.Publish(
		notif.GcpGkeKubernetesRuntimeInstanceDeleteSubject,
		*notifPayload,
	); err != nil {
		return fmt.Errorf("failed to publish delete notification: %w", err)
	}
	return nil
}

// buildGkeInfra constructs a KubernetesRuntimeInfraGKE from API objects.
// requireSameProject reports whether a service account belongs to the project a
// runtime is being created in.
//
// Where the account came from makes no difference to this: a credential stored
// on the provider naming another project reaches the same binding path as an
// ambient identity would, so both go through here.
//
// A workload identity binding is addressed as projects/<project>/serviceAccounts
// /<account>, so an account from elsewhere is not named by that path - and the
// failure would land after the cluster's network, control plane and node pool
// are provisioned. An account whose project cannot be read from its address is
// refused for the same reason: the binding would be attempted blind.
func requireSameProject(serviceAccountEmail, projectID, providerName string) error {
	const domainSuffix = ".iam.gserviceaccount.com"

	at := strings.Index(serviceAccountEmail, "@")
	if at < 0 || !strings.HasSuffix(serviceAccountEmail, domainSuffix) {
		return fmt.Errorf(
			"the ambient service account %s is not addressable as a project service account, so the workload identity binding for GCP provider %s cannot name it",
			serviceAccountEmail,
			providerName,
		)
	}

	accountProject := strings.TrimSuffix(serviceAccountEmail[at+1:], domainSuffix)
	if accountProject != projectID {
		return fmt.Errorf(
			"this control plane runs as %s in project %s, but GCP provider %s creates runtimes in project %s: the workload identity binding is made in the runtime's project and cannot name an account from another one",
			serviceAccountEmail,
			accountProject,
			providerName,
			projectID,
		)
	}

	return nil
}

func buildGkeInfra(
	r *controller.Reconciler,
	instance *v0.GcpGkeKubernetesRuntimeInstance,
	definition *v0.GcpGkeKubernetesRuntimeDefinition,
	log *logr.Logger,
) (*provider.KubernetesRuntimeInfraGKE, error) {
	gcpProvider, err := client.GetGcpProviderByID(
		r.APIClient,
		r.APIServer,
		*instance.GcpProviderID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve GCP provider by ID: %w", err)
	}

	allowedCidrs, err := v0.ParseCidrs("AllowedCidrs", definition.AllowedCidrs)
	if err != nil {
		return nil, fmt.Errorf("failed to read the definition's AllowedCidrs: %w", err)
	}

	infraGKE := (&provider.KubernetesRuntimeInfraGKE{
		PulumiWorkspace: provider.PulumiWorkspace{
			RuntimeInstanceName: *instance.Name,
			Logger:              log,
		},
		ProjectID:              *gcpProvider.ProjectID,
		Region:                 *instance.Region,
		ZoneCount:              int32(util.Deref(definition.ZoneCount)),
		WorkerNodeInitialCount: int32(*definition.DefaultNodeGroupInitialSize),
		MachineType:            *definition.DefaultNodeGroupInstanceType,
		MinNodeCount:           int32(*definition.DefaultNodeGroupMinimumSize),
		MaxNodeCount:           int32(*definition.DefaultNodeGroupMaximumSize),
		PrivateApi:             definition.PrivateApi != nil && *definition.PrivateApi,
		Version:                v0.KubernetesVersionOrDefault(definition.KubernetesVersion),
		DeletionProtection:     definition.DeletionProtection != nil && *definition.DeletionProtection,
		ReleaseChannel:         v0.GkeReleaseChannelOrDefault(definition.ReleaseChannel),
		MaintenanceWindowDays:  v0.GkeMaintenanceWindowDaysOrDefault(definition.MaintenanceWindowDays),
		MaintenanceWindowStart: v0.GkeMaintenanceWindowStartOrDefault(definition.MaintenanceWindowStart),
		MaintenanceWindowHours: v0.GkeMaintenanceWindowHoursOrDefault(definition.MaintenanceWindowHours),
		AllowedCidrs:           allowedCidrs,
		ReserveNatAddress:      instance.ReservedNatAddress != nil && *instance.ReservedNatAddress,
		SecretsEncryptionKey:   v0.GkeSettingOrApplied(definition.SecretsEncryptionKey, instance.SecretsEncryptionKey),
		BootDiskType:           v0.GkeSettingOrApplied(definition.BootDiskType, instance.BootDiskType),
		BootDiskSizeGb:         v0.GkeSettingOrApplied(definition.BootDiskSizeGb, instance.BootDiskSizeGb),
		BootDiskKmsKey:         v0.GkeSettingOrApplied(definition.BootDiskKmsKey, instance.BootDiskKmsKey),
		SecureBoot:             v0.GkeSettingOrApplied(definition.SecureBoot, instance.SecureBoot),
		IntranodeVisibility:    v0.GkeSettingOrApplied(definition.IntranodeVisibility, instance.IntranodeVisibility),
	}).InitPulumiProject()
	// the cluster is found where it was created, which a zonal cluster's
	// region alone doesn't say
	infraGKE.KeepInventoryLocation(instance.ResourceInventory)

	// a cluster whose public endpoint is restricted also admits the control
	// plane that manages it.  The lookup is skipped for a private cluster,
	// which the control plane reaches through its DNS endpoint, and for a
	// cluster being deleted, which does not provision anything.
	if len(allowedCidrs) > 0 && !infraGKE.PrivateApi && instance.DeletionScheduled == nil {
		controlPlaneEgressCidrs, err := provider.ControlPlaneEgressCidrs(
			r.APIClient,
			r.APIServer,
			*instance.KubernetesRuntimeInstanceID,
			log,
		)
		if err != nil {
			return nil, err
		}
		infraGKE.ControlPlaneEgressCidrs = controlPlaneEgressCidrs
	}

	// The workload identity binding made after the cluster is created names this
	// account, so it has to be known before any of the cluster is provisioned -
	// not discovered missing once the network, control plane and node pool are
	// already up.
	if gcpProvider.ServiceAccountCredentials != nil && *gcpProvider.ServiceAccountCredentials != "" {
		// the API stores and returns this field encrypted; the auth and Pulumi
		// paths need the service account JSON itself
		decryptedCredentials, err := encryption.Decrypt(r.EncryptionKey, *gcpProvider.ServiceAccountCredentials)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt GCP provider service account credentials: %w", err)
		}

		infraGKE.ServiceAccountCredentials = decryptedCredentials
		email, err := util.GcpServiceAccountEmail(infraGKE.ServiceAccountCredentials)
		if err != nil {
			return nil, fmt.Errorf("failed to extract service account email: %w", err)
		}

		if err := requireSameProject(email, infraGKE.ProjectID, util.DerefString(gcpProvider.Name)); err != nil {
			return nil, err
		}

		infraGKE.ServiceAccountEmail = email
	} else {
		// No stored key: this controller authenticates with the ambient identity
		// GCP gives it, and that identity is the account to bind.
		email, err := gcpauth.AmbientServiceAccountEmail(context.Background())
		if err != nil {
			return nil, fmt.Errorf(
				"GCP provider %s stores no service account credentials and no ambient service account could be resolved, so the workload identity binding has no account to name: %w",
				*gcpProvider.Name,
				err,
			)
		}

		if err := requireSameProject(email, infraGKE.ProjectID, util.DerefString(gcpProvider.Name)); err != nil {
			return nil, err
		}

		infraGKE.ServiceAccountEmail = email
	}

	return infraGKE, nil
}

// DeletionRefusal returns a *v0.DeletionProtectedError while the GKE
// definition of the cluster has DeletionProtection set.  It reads the
// definition again, as it may have changed since the delete was scheduled.
func (g *gkeLifecycle) DeletionRefusal() error {
	latest, err := client.GetGcpGkeKubernetesRuntimeInstanceByID(g.r.APIClient, g.r.APIServer, g.instanceID)
	if err != nil {
		return fmt.Errorf("failed to get GKE instance for its deletion protection: %w", err)
	}
	definition, err := client.GetGcpGkeKubernetesRuntimeDefinitionByID(
		g.r.APIClient,
		g.r.APIServer,
		*latest.GcpGkeKubernetesRuntimeDefinitionID,
	)
	if err != nil {
		return fmt.Errorf("failed to get GKE definition for its deletion protection: %w", err)
	}

	return v0.ProviderDefinitionDeletionProtection(definition)
}
