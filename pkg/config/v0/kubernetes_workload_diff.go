package v0

import (
	"errors"
	"fmt"
	"net/http"

	api "github.com/threeport/threeport/pkg/api/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	errWorkloadDiffNameMissing     = "missing required field in config: Name"
	errWorkloadDiffInstanceMissing = "missing required field in config: KubernetesWorkloadInstance.Name"
)

// KubernetesWorkloadDiffConfig is the config for a workload diff.
// It names related objects instead of their ids.
type KubernetesWorkloadDiffConfig struct {
	KubernetesWorkloadDiff KubernetesWorkloadDiffValues
}

// KubernetesWorkloadDiffValues contains the attributes needed to manage a workload diff.
type KubernetesWorkloadDiffValues struct {
	// The name of the workload diff.
	Name *string

	// The kubernetes runtime that the comparison reads.
	// The workload instance supplies this runtime when the config names none.
	KubernetesRuntimeInstance *KubernetesRuntimeInstanceValues

	// The workload instance that the comparison reads.
	KubernetesWorkloadInstance *KubernetesWorkloadInstanceValues

	// The deployed workload definition this comparison covers.
	// The workload instance supplies this definition when the config names none.
	BaselineKubernetesWorkloadDefinition *KubernetesWorkloadDefinitionValues

	// The proposed workload manifests.
	YAMLDocument *string

	// The comparison of the proposed objects to the live objects.
	Diff *string

	// Whether the controller has stored the comparison.
	Reconciled *bool

	// The age of the workload diff.
	Age *string
}

// Get gets workload diffs from the Threeport API.
// A name returns that workload diff. No name returns every workload diff.
func (w *KubernetesWorkloadDiffConfig) Get(
	apiClient *http.Client,
	apiEndpoint string,
) (*[]KubernetesWorkloadDiffConfig, error) {
	values := w.KubernetesWorkloadDiff

	// read one workload diff, or every workload diff
	var workloadDiffs *[]api.KubernetesWorkloadDiff
	switch {
	case values.Name != nil:
		workloadDiff, err := client.GetKubernetesWorkloadDiffByName(apiClient, apiEndpoint, *values.Name)
		if err != nil {
			return nil, fmt.Errorf("failed to get kubernetes workload diff with name %s: %w", *values.Name, err)
		}
		workloadDiffs = &[]api.KubernetesWorkloadDiff{*workloadDiff}
	default:
		listed, err := client.GetKubernetesWorkloadDiffs(apiClient, apiEndpoint)
		if err != nil {
			return nil, fmt.Errorf("failed to get kubernetes workload diffs from Threeport API: %w", err)
		}
		workloadDiffs = listed
	}
	if workloadDiffs == nil {
		empty := []KubernetesWorkloadDiffConfig{}
		return &empty, nil
	}

	// return each workload diff with the names of the objects it covers
	configs := []KubernetesWorkloadDiffConfig{}
	for i := range *workloadDiffs {
		config, err := workloadDiffConfig(apiClient, apiEndpoint, &(*workloadDiffs)[i])
		if err != nil {
			return nil, err
		}
		configs = append(configs, *config)
	}

	return &configs, nil
}

// Create creates a workload diff in the Threeport API.
func (w *KubernetesWorkloadDiffConfig) Create(
	apiClient *http.Client,
	apiEndpoint string,
) (*KubernetesWorkloadDiffConfig, error) {
	// reject a config the API cannot store
	if err := w.Validate(); err != nil {
		return nil, fmt.Errorf("failed to validate kubernetes workload diff config: %w", err)
	}

	// resolve the named objects
	instanceID, err := workloadDiffReferences(apiClient, apiEndpoint, w.KubernetesWorkloadDiff)
	if err != nil {
		return nil, err
	}

	// store the proposal
	created, err := client.CreateKubernetesWorkloadDiff(
		apiClient,
		apiEndpoint,
		&api.KubernetesWorkloadDiff{
			Name:                         w.KubernetesWorkloadDiff.Name,
			KubernetesWorkloadInstanceID: instanceID,
			YAMLDocument:                 w.KubernetesWorkloadDiff.YAMLDocument,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes workload diff in threeport API: %w", err)
	}

	return &KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name:                                 created.Name,
			KubernetesRuntimeInstance:            w.KubernetesWorkloadDiff.KubernetesRuntimeInstance,
			KubernetesWorkloadInstance:           w.KubernetesWorkloadDiff.KubernetesWorkloadInstance,
			BaselineKubernetesWorkloadDefinition: w.KubernetesWorkloadDiff.BaselineKubernetesWorkloadDefinition,
			YAMLDocument:                         w.KubernetesWorkloadDiff.YAMLDocument,
			Age:                                  util.Ptr(util.GetAgeFormatted(created.CreatedAt)),
		},
	}, nil
}

// Replace writes the user fields of one stored workload diff.
// The name argument selects the row, and the config supplies the fields.
// Replace keeps the comparison text and clears completion when the proposal changes.
func (w *KubernetesWorkloadDiffConfig) Replace(
	apiClient *http.Client,
	apiEndpoint string,
	name string,
) (*KubernetesWorkloadDiffConfig, error) {
	// reject a config the API cannot store
	if err := w.Validate(); err != nil {
		return nil, fmt.Errorf("failed to validate kubernetes workload diff config: %w", err)
	}

	// read the stored row
	existing, err := client.GetKubernetesWorkloadDiffByName(apiClient, apiEndpoint, name)
	if err != nil {
		return nil, fmt.Errorf("failed to find kubernetes workload diff with name %s: %w", name, err)
	}

	// resolve the named objects
	instanceID, err := workloadDiffReferences(apiClient, apiEndpoint, w.KubernetesWorkloadDiff)
	if err != nil {
		return nil, err
	}

	// keep the stored comparison and clear completion when the proposal changes
	updated := util.Ptr(*existing)
	updated.Name = w.KubernetesWorkloadDiff.Name
	updated.KubernetesWorkloadInstanceID = instanceID
	updated.YAMLDocument = w.KubernetesWorkloadDiff.YAMLDocument
	if proposalChanged(existing, instanceID, w.KubernetesWorkloadDiff.YAMLDocument) {
		updated.Reconciled = util.Ptr(false)
	}
	replaced, err := client.ReplaceKubernetesWorkloadDiff(apiClient, apiEndpoint, updated)
	if err != nil {
		return nil, fmt.Errorf("failed to replace kubernetes workload diff in threeport API: %w", err)
	}

	return &KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name:                                 replaced.Name,
			KubernetesRuntimeInstance:            w.KubernetesWorkloadDiff.KubernetesRuntimeInstance,
			KubernetesWorkloadInstance:           w.KubernetesWorkloadDiff.KubernetesWorkloadInstance,
			BaselineKubernetesWorkloadDefinition: w.KubernetesWorkloadDiff.BaselineKubernetesWorkloadDefinition,
			YAMLDocument:                         w.KubernetesWorkloadDiff.YAMLDocument,
			Diff:                                 replaced.Diff,
			Age:                                  util.Ptr(util.GetAgeFormatted(replaced.CreatedAt)),
		},
	}, nil
}

// Delete deletes a workload diff from the Threeport API.
// Delete leaves the compared cluster objects in place.
func (w *KubernetesWorkloadDiffConfig) Delete(
	apiClient *http.Client,
	apiEndpoint string,
) (*KubernetesWorkloadDiffConfig, error) {
	values := w.KubernetesWorkloadDiff

	// require the name before the lookup
	if values.Name == nil || *values.Name == "" {
		return nil, errors.New(errWorkloadDiffNameMissing)
	}

	// read the stored row
	workloadDiff, err := client.GetKubernetesWorkloadDiffByName(apiClient, apiEndpoint, *values.Name)
	if err != nil {
		return nil, fmt.Errorf("failed to find kubernetes workload diff with name %s: %w", *values.Name, err)
	}

	// delete the row
	deleted, err := client.DeleteKubernetesWorkloadDiff(apiClient, apiEndpoint, *workloadDiff.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to delete kubernetes workload diff from Threeport API: %w", err)
	}

	return &KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name: deleted.Name,
		},
	}, nil
}

// Validate checks the fields a workload diff config must set.
func (w *KubernetesWorkloadDiffConfig) Validate() error {
	values := w.KubernetesWorkloadDiff
	multiError := util.MultiError{}

	// require the name
	if values.Name == nil {
		multiError.AppendError(errors.New(errWorkloadDiffNameMissing))
	}

	// require the workload instance this comparison covers
	if values.KubernetesWorkloadInstance == nil ||
		values.KubernetesWorkloadInstance.Name == nil ||
		*values.KubernetesWorkloadInstance.Name == "" {
		multiError.AppendError(errors.New(errWorkloadDiffInstanceMissing))
	}

	return multiError.Error()
}

// proposalChanged reports whether the replacement names another instance or another manifest.
func proposalChanged(existing *api.KubernetesWorkloadDiff, instanceID *uint, yamlDocument *string) bool {
	// a missing row has nothing to keep
	if existing == nil {
		return true
	}

	// the instance selects the live objects
	if (existing.KubernetesWorkloadInstanceID == nil) != (instanceID == nil) {
		return true
	}
	if existing.KubernetesWorkloadInstanceID != nil && *existing.KubernetesWorkloadInstanceID != *instanceID {
		return true
	}

	// the manifest is the proposal
	if (existing.YAMLDocument == nil) != (yamlDocument == nil) {
		return true
	}
	if existing.YAMLDocument != nil && *existing.YAMLDocument != *yamlDocument {
		return true
	}

	return false
}

// workloadDiffReferences resolves the workload instance a workload diff stores.
// A named definition or runtime must be the one that instance records.
func workloadDiffReferences(
	apiClient *http.Client,
	apiEndpoint string,
	values KubernetesWorkloadDiffValues,
) (*uint, error) {
	// the instance selects the runtime and the live objects
	if values.KubernetesWorkloadInstance == nil ||
		values.KubernetesWorkloadInstance.Name == nil ||
		*values.KubernetesWorkloadInstance.Name == "" {
		return nil, errors.New(errWorkloadDiffInstanceMissing)
	}
	instance, err := client.GetKubernetesWorkloadInstanceByName(
		apiClient,
		apiEndpoint,
		*values.KubernetesWorkloadInstance.Name,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"failed to get kubernetes workload instance by name %s: %w",
			*values.KubernetesWorkloadInstance.Name,
			err,
		)
	}

	// a named definition must be the one the instance was deployed from
	if values.BaselineKubernetesWorkloadDefinition != nil &&
		values.BaselineKubernetesWorkloadDefinition.Name != nil &&
		*values.BaselineKubernetesWorkloadDefinition.Name != "" {
		baseline, err := client.GetKubernetesWorkloadDefinitionByName(
			apiClient,
			apiEndpoint,
			*values.BaselineKubernetesWorkloadDefinition.Name,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"failed to get kubernetes workload definition by name %s: %w",
				*values.BaselineKubernetesWorkloadDefinition.Name,
				err,
			)
		}
		if instance.KubernetesWorkloadDefinitionID == nil || baseline.ID == nil || *instance.KubernetesWorkloadDefinitionID != *baseline.ID {
			return nil, errors.New("workload instance does not belong to the baseline workload definition")
		}
	}
	if err := rejectDifferentRuntime(apiClient, apiEndpoint, values.KubernetesRuntimeInstance, instance.KubernetesRuntimeInstanceID); err != nil {
		return nil, err
	}

	return instance.ID, nil
}

// rejectDifferentRuntime rejects a runtime name that is not the instance runtime.
func rejectDifferentRuntime(
	apiClient *http.Client,
	apiEndpoint string,
	runtime *KubernetesRuntimeInstanceValues,
	instanceRuntimeID *uint,
) error {
	// an omitted runtime uses the instance runtime
	if runtime == nil || runtime.Name == nil || *runtime.Name == "" {
		return nil
	}

	// require the named runtime to be the instance runtime
	named, err := client.GetKubernetesRuntimeInstanceByName(apiClient, apiEndpoint, *runtime.Name)
	if err != nil {
		return fmt.Errorf("failed to get kubernetes runtime instance by name %s: %w", *runtime.Name, err)
	}
	if named.ID == nil || instanceRuntimeID == nil || *named.ID != *instanceRuntimeID {
		return errors.New("kubernetes runtime instance does not match the workload instance")
	}

	return nil
}

// workloadDiffConfig returns a config for one stored workload diff.
func workloadDiffConfig(
	apiClient *http.Client,
	apiEndpoint string,
	workloadDiff *api.KubernetesWorkloadDiff,
) (*KubernetesWorkloadDiffConfig, error) {
	// read the instance, then the runtime and definition it records
	var runtime *KubernetesRuntimeInstanceValues
	var instance *KubernetesWorkloadInstanceValues
	var baseline *KubernetesWorkloadDefinitionValues
	if workloadDiff.KubernetesWorkloadInstanceID != nil {
		found, err := client.GetKubernetesWorkloadInstanceByID(apiClient, apiEndpoint, *workloadDiff.KubernetesWorkloadInstanceID)
		if err == nil {
			instance = &KubernetesWorkloadInstanceValues{Name: found.Name}
			if found.KubernetesRuntimeInstanceID != nil {
				runtimeFound, runtimeErr := client.GetKubernetesRuntimeInstanceByID(
					apiClient,
					apiEndpoint,
					*found.KubernetesRuntimeInstanceID,
				)
				if runtimeErr == nil {
					runtime = &KubernetesRuntimeInstanceValues{Name: runtimeFound.Name}
				}
			}
			if found.KubernetesWorkloadDefinitionID != nil {
				definitionFound, definitionErr := client.GetKubernetesWorkloadDefinitionByID(
					apiClient,
					apiEndpoint,
					*found.KubernetesWorkloadDefinitionID,
				)
				if definitionErr == nil {
					baseline = &KubernetesWorkloadDefinitionValues{Name: definitionFound.Name}
				}
			}
		}
	}

	return &KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name:                                 workloadDiff.Name,
			KubernetesRuntimeInstance:            runtime,
			KubernetesWorkloadInstance:           instance,
			BaselineKubernetesWorkloadDefinition: baseline,
			YAMLDocument:                         workloadDiff.YAMLDocument,
			Diff:                                 workloadDiff.Diff,
			Reconciled:                           workloadDiff.Reconciled,
			Age:                                  util.Ptr(util.GetAgeFormatted(workloadDiff.CreatedAt)),
		},
	}, nil
}
