package v0

import (
	"errors"
	"fmt"
	"net/http"

	api "github.com/threeport/threeport/pkg/api/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const errWorkloadDiffNameMissing = "missing required field in config: Name"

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
	BaselineKubernetesWorkloadDefinition *KubernetesWorkloadDefinitionValues

	// The proposed workload manifests.
	YAMLDocument *string

	// The comparison of the proposed objects to the live objects.
	Diff *string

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
	runtimeID, instanceID, baselineID, err := workloadDiffReferences(apiClient, apiEndpoint, w.KubernetesWorkloadDiff)
	if err != nil {
		return nil, err
	}

	// store the proposal
	created, err := client.CreateKubernetesWorkloadDiff(
		apiClient,
		apiEndpoint,
		&api.KubernetesWorkloadDiff{
			Name:                                   w.KubernetesWorkloadDiff.Name,
			KubernetesRuntimeInstanceID:            runtimeID,
			KubernetesWorkloadInstanceID:           instanceID,
			BaselineKubernetesWorkloadDefinitionID: baselineID,
			YAMLDocument:                           w.KubernetesWorkloadDiff.YAMLDocument,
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
// Replace keeps the comparison text the controller wrote.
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
	runtimeID, instanceID, baselineID, err := workloadDiffReferences(apiClient, apiEndpoint, w.KubernetesWorkloadDiff)
	if err != nil {
		return nil, err
	}

	// replace the user fields and keep the stored comparison
	updated := util.Ptr(*existing)
	updated.Name = w.KubernetesWorkloadDiff.Name
	updated.KubernetesRuntimeInstanceID = runtimeID
	updated.KubernetesWorkloadInstanceID = instanceID
	updated.BaselineKubernetesWorkloadDefinitionID = baselineID
	updated.YAMLDocument = w.KubernetesWorkloadDiff.YAMLDocument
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

	// require the workload definition this comparison covers
	if values.BaselineKubernetesWorkloadDefinition == nil || values.BaselineKubernetesWorkloadDefinition.Name == nil {
		multiError.AppendError(errors.New("missing required field in config: BaselineKubernetesWorkloadDefinition.Name"))
	}

	// require manifests or a workload instance to compare
	instanceNamed := values.KubernetesWorkloadInstance != nil && values.KubernetesWorkloadInstance.Name != nil
	if values.YAMLDocument == nil && !instanceNamed {
		multiError.AppendError(errors.New("missing required field in config: YAMLDocument or KubernetesWorkloadInstance.Name"))
	}

	return multiError.Error()
}

// workloadDiffReferences resolves the named objects a workload diff stores.
func workloadDiffReferences(
	apiClient *http.Client,
	apiEndpoint string,
	values KubernetesWorkloadDiffValues,
) (*uint, *uint, *uint, error) {
	// read the workload definition this comparison covers
	baseline, err := client.GetKubernetesWorkloadDefinitionByName(
		apiClient,
		apiEndpoint,
		*values.BaselineKubernetesWorkloadDefinition.Name,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf(
			"failed to get kubernetes workload definition by name %s: %w",
			*values.BaselineKubernetesWorkloadDefinition.Name,
			err,
		)
	}

	// a named instance selects the runtime and the live objects
	if values.KubernetesWorkloadInstance != nil && values.KubernetesWorkloadInstance.Name != nil {
		instance, err := client.GetKubernetesWorkloadInstanceByName(
			apiClient,
			apiEndpoint,
			*values.KubernetesWorkloadInstance.Name,
		)
		if err != nil {
			return nil, nil, nil, fmt.Errorf(
				"failed to get kubernetes workload instance by name %s: %w",
				*values.KubernetesWorkloadInstance.Name,
				err,
			)
		}
		if instance.KubernetesWorkloadDefinitionID == nil || baseline.ID == nil || *instance.KubernetesWorkloadDefinitionID != *baseline.ID {
			return nil, nil, nil, errors.New("workload instance does not belong to the baseline workload definition")
		}
		if err := rejectDifferentRuntime(apiClient, apiEndpoint, values.KubernetesRuntimeInstance, instance.KubernetesRuntimeInstanceID); err != nil {
			return nil, nil, nil, err
		}

		return instance.KubernetesRuntimeInstanceID, instance.ID, baseline.ID, nil
	}

	// no instance, so the config names the runtime
	runtime, err := getKubernetesRuntimeInstanceByNameOrDefault(apiClient, apiEndpoint, values.KubernetesRuntimeInstance)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to get kubernetes runtime instance: %w", err)
	}

	return runtime.ID, nil, baseline.ID, nil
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
	// read the names of the objects this comparison covers
	var runtime *KubernetesRuntimeInstanceValues
	if workloadDiff.KubernetesRuntimeInstanceID != nil {
		found, err := client.GetKubernetesRuntimeInstanceByID(apiClient, apiEndpoint, *workloadDiff.KubernetesRuntimeInstanceID)
		if err == nil {
			runtime = &KubernetesRuntimeInstanceValues{Name: found.Name}
		}
	}
	var instance *KubernetesWorkloadInstanceValues
	if workloadDiff.KubernetesWorkloadInstanceID != nil {
		found, err := client.GetKubernetesWorkloadInstanceByID(apiClient, apiEndpoint, *workloadDiff.KubernetesWorkloadInstanceID)
		if err == nil {
			instance = &KubernetesWorkloadInstanceValues{Name: found.Name}
		}
	}
	var baseline *KubernetesWorkloadDefinitionValues
	if workloadDiff.BaselineKubernetesWorkloadDefinitionID != nil {
		found, err := client.GetKubernetesWorkloadDefinitionByID(
			apiClient,
			apiEndpoint,
			*workloadDiff.BaselineKubernetesWorkloadDefinitionID,
		)
		if err == nil {
			baseline = &KubernetesWorkloadDefinitionValues{Name: found.Name}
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
			Age:                                  util.Ptr(util.GetAgeFormatted(workloadDiff.CreatedAt)),
		},
	}, nil
}
