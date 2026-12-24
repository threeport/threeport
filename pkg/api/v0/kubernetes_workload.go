package v0

import (
	"time"

	"gorm.io/datatypes"
)

const (
	PathKubernetesWorkloadResourceDefinitionSets = "/v0/kubernetes-workload-resource-definition-sets"
)

// KubernetesWorkloadDefinition is a collection of Kubernetes manifests that
// define a distinct workload.
type KubernetesWorkloadDefinition struct {
	Common         `swaggerignore:"true" mapstructure:",squash"`
	Definition     `mapstructure:",squash"`
	Reconciliation `mapstructure:",squash"`

	// The yaml manifests that define the workload configuration.
	YAMLDocument *string `validate:"required" gorm:"not null"`

	// The associated kubernetes workload resource definitions that are derived.
	KubernetesWorkloadResourceDefinitions []*KubernetesWorkloadResourceDefinition `validate:"optional,association"`

	// The associated kubernetes workload instances that are deployed from this definition.
	KubernetesWorkloadInstances []*KubernetesWorkloadInstance `validate:"optional,association"`
}

// KubernetesWorkloadResourceDefinition is an individual Kubernetes resource manifest.
type KubernetesWorkloadResourceDefinition struct {
	Common `swaggerignore:"true" mapstructure:",squash"`

	// The individual manifest in JSON format.
	JSONDefinition *datatypes.JSON `validate:"required" gorm:"not null" swaggertype:"object"`

	// The kubernetes workload definition this resource belongs to.
	KubernetesWorkloadDefinitionID *uint `validate:"required" gorm:"not null"`
}

// KubernetesWorkloadInstance is a deployed instance of a kubernetes workload.
type KubernetesWorkloadInstance struct {
	Common         `swaggerignore:"true" mapstructure:",squash"`
	Instance       `mapstructure:",squash"`
	Reconciliation `mapstructure:",squash"`

	// The kubernetes runtime to which the workload is deployed.
	KubernetesRuntimeInstanceID *uint `validate:"required" gorm:"not null" relationship:"requires"`

	// The definition used to configure the kubernetes workload instance.
	KubernetesWorkloadDefinitionID *uint `validate:"required" gorm:"not null" relationship:"requires"`

	// The kubernetes workload instance whose namespace this instance deploys
	// into.  That instance owns the namespace and can't be deleted while this
	// one exists.  It must run in the same kubernetes runtime.  When unset,
	// this instance has a namespace of its own.  It can only be set when the
	// instance is created.
	NamespaceKubernetesWorkloadInstanceID *uint `validate:"optional" relationship:"requires;type:KubernetesWorkloadInstance"`

	// The associated kubernetes workload resource instances that are derived.
	KubernetesWorkloadResourceInstances []*KubernetesWorkloadResourceInstance `validate:"optional,association"`

	// The latest status of a kubernetes workload instance.
	Status *string `validate:"optional"`

	// KustomizeOverlay is the body of a kustomization.yaml applied on top of
	// the workload definition's base manifests for this instance alone -
	// patches, configMapGenerator, secretGenerator, images, replicas, etc.
	// The `resources:` key is injected automatically from the definition's
	// resource definitions (not its raw YAMLDocument - reconciliation
	// always renders from the same resource definitions a plain instance
	// of this workload would use) and must not be set here. Limited to 64
	// KiB (65536 bytes). Immutable once set: it is only ever rendered at
	// instance creation, so a later request that changes it is rejected
	// rather than silently accepted and never applied.
	KustomizeOverlay *string `validate:"optional"`
}

// KubernetesWorkloadResourceInstance is a Kubernetes resource instance.
type KubernetesWorkloadResourceInstance struct {
	Common `swaggerignore:"true" mapstructure:",squash"`

	// The individual manifest in JSON format.  This field is a superset of
	// KubernetesWorkloadResourceDefinition.JSONDefinition in that it has
	// namespace management and other configuration — such as resource
	// allocation management — added.
	JSONDefinition *datatypes.JSON `validate:"required" gorm:"not null" swaggertype:"object"`

	// The kubernetes workload instance this resource belongs to.
	KubernetesWorkloadInstanceID *uint `validate:"required" gorm:"not null"`

	// The most recent operation performed on a Kubernetes resource in the
	// kubernetes runtime.
	LastOperation *string `validate:"optional"`

	// Indicates if object is considered to be reconciled by kubernetes
	// kubernetes workload controller.
	Reconciled *bool `validate:"optional" gorm:"default:false"`

	// The JSON definition of a Kubernetes resource as stored in etcd in the
	// kubernetes runtime.
	RuntimeDefinition *datatypes.JSON `validate:"optional" swaggertype:"object"`

	// Whether another controller has scheduled this resource for deletion
	ScheduledForDeletion *time.Time `validate:"optional"`
}

// KubernetesWorkloadDiff is a comparison of proposed workload objects to the
// objects currently in a kubernetes runtime. An empty Diff changes nothing.
type KubernetesWorkloadDiff struct {
	Common         `swaggerignore:"true" mapstructure:",squash"`
	Reconciliation `mapstructure:",squash"`

	// An arbitrary name for the workload diff.
	Name *string `validate:"required" gorm:"not null;uniqueIndex:,where:deleted_at IS NULL"`

	// The kubernetes workload instance whose runtime and definition are read.
	KubernetesWorkloadInstanceID *uint `validate:"required" gorm:"not null"`

	// The proposed workload manifests.
	YAMLDocument *string `validate:"optional"`

	// The comparison of the proposed objects to the live objects.
	Diff *string `validate:"optional"`
}
