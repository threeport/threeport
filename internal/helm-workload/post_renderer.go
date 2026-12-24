package helmworkload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"gorm.io/datatypes"
	helmkube "helm.sh/helm/v3/pkg/kube"
	"helm.sh/helm/v3/pkg/releaseutil"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	yamlserailizer "k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"sigs.k8s.io/yaml"

	"github.com/threeport/threeport/internal/agent"
	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// ThreeportPostRenderer implements the postrender.PostRenderer interface for
// Threeport purposes.
type ThreeportPostRenderer struct {
	HelmWorkloadDefinition *v0.HelmWorkloadDefinition
	HelmWorkloadInstance   *v0.HelmWorkloadInstance
}

// Run modifies the rendered manifests to add threeport labels that allow the
// threeport agent to monitor the workload.
func (p *ThreeportPostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	splitManifests := releaseutil.SplitManifests(renderedManifests.String())

	// SplitManifests returns a map, and ranging over a map visits its keys in a
	// random order. Left unsorted, the same chart post-renders to a different
	// manifest on every run: helm records a new revision for an upgrade that
	// changed nothing, and anything comparing a render against the deployed
	// release sees a difference that is not there. The keys it hands back are
	// integer-sortable for exactly this, and sorting them restores the order the
	// chart was rendered in.
	manifestKeys := make([]string, 0, len(splitManifests))
	for key := range splitManifests {
		manifestKeys = append(manifestKeys, key)
	}
	sort.Sort(releaseutil.BySplitManifestsOrder(manifestKeys))

	var postRenderedManifests string
	for _, manifestKey := range manifestKeys {
		manifest := splitManifests[manifestKey]
		// Skip completely empty manifests
		trimmedManifest := bytes.TrimSpace([]byte(manifest))
		if len(trimmedManifest) == 0 {
			continue
		}

		// Check if this is just a YAML separator or only contains comments
		lines := bytes.Split(trimmedManifest, []byte("\n"))
		onlyCommentsOrEmpty := true
		for _, line := range lines {
			lineContent := bytes.TrimSpace(line)
			if len(lineContent) > 0 && !bytes.HasPrefix(lineContent, []byte("#")) && string(lineContent) != "---" {
				onlyCommentsOrEmpty = false
				break
			}
		}

		if onlyCommentsOrEmpty {
			continue
		}

		// convert to unstructured kube object
		serializer := yamlserailizer.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)
		kubeObject := &unstructured.Unstructured{}
		_, _, err := serializer.Decode([]byte(manifest), nil, kubeObject)
		if err != nil {
			// Check if this is a YAML document with "---" but no content
			if len(bytes.TrimSpace(trimmedManifest)) == 0 || string(bytes.TrimSpace(trimmedManifest)) == "---" {
				continue
			}

			// For other decoding errors, return the error
			return nil, fmt.Errorf("failed to decode YAML manifest to unstructured object: %w", err)
		}

		// Check if the object has kind and apiVersion
		if kubeObject.GetKind() == "" || kubeObject.GetAPIVersion() == "" {
			return nil, fmt.Errorf("invalid Kubernetes manifest: missing Kind or apiVersion")
		}

		// set the namespace and the labels that signal the threeport agent
		kubeObject, err = p.placeObject(kubeObject)
		if err != nil {
			return nil, err
		}

		// convert unstructured kube object back to yaml
		yamlBytes, err := yaml.Marshal(kubeObject)
		if err != nil {
			return nil, fmt.Errorf("failed to convert unstructured object back to YAML: %w", err)
		}

		// add to post-rendered manifests
		postRenderedManifests += "---\n"
		postRenderedManifests += string(yamlBytes)
	}

	// append additional resources to post-rendered manifests
	// from helm workload definition
	postRenderedManifests, err := p.AppendAdditionalResources(
		postRenderedManifests,
		p.HelmWorkloadDefinition.AdditionalResources,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to append additional resources from helm workload definition: %w", err)
	}

	// append additional resources to post-rendered manifests
	// from helm workload instance
	postRenderedManifests, err = p.AppendAdditionalResources(
		postRenderedManifests,
		p.HelmWorkloadInstance.AdditionalResources,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to append additional resources from helm workload instance: %w", err)
	}

	return bytes.NewBuffer([]byte(postRenderedManifests)), nil
}

// AppendAdditionalResources appends additional resources to the given manifests.
func (p *ThreeportPostRenderer) AppendAdditionalResources(
	manifests string,
	additionalResources *datatypes.JSONSlice[datatypes.JSON],
) (string, error) {
	if additionalResources == nil {
		return manifests, nil
	}

	var output []string
	for _, additionalResource := range *additionalResources {
		var additionalResourceUnmarshaled map[string]interface{}
		err := json.Unmarshal([]byte(additionalResource), &additionalResourceUnmarshaled)
		if err != nil {
			return manifests, fmt.Errorf("failed to unmarshal vol json: %w", err)
		}

		// set the namespace and labels as on the chart's own resources
		kubeObject, err := p.placeObject(&unstructured.Unstructured{Object: additionalResourceUnmarshaled})
		if err != nil {
			return manifests, err
		}

		// convert unstructured kube object back to yaml
		yamlBytes, err := yaml.Marshal(kubeObject)
		if err != nil {
			return "", fmt.Errorf("failed to convert unstructured object back to YAML: %w", err)
		}

		output = append(output, string(yamlBytes))
	}

	return manifests + util.HyphenDelimitedString(output), nil
}

// placeObject assigns an object to the release namespace and labels it for the
// helm workload instance.
func (p *ThreeportPostRenderer) placeObject(
	kubeObject *unstructured.Unstructured,
) (*unstructured.Unstructured, error) {
	// refuse a second namespace when another workload owns this one
	if kubeObject.GetKind() == workload_util.NamespaceKind &&
		p.HelmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID != nil {
		return nil, workload_util.SharedNamespaceError(fmt.Sprintf(
			"failed to deploy into shared namespace %s: the chart must not include Namespace %s",
			util.Deref(p.HelmWorkloadInstance.ReleaseNamespace),
			kubeObject.GetName(),
		))
	}

	// set the namespace
	if p.HelmWorkloadInstance.ReleaseNamespace != nil {
		kubeObject.SetNamespace(*p.HelmWorkloadInstance.ReleaseNamespace)
	}

	// have helm leave a namespace in place, since another workload can use it
	if kubeObject.GetKind() == workload_util.NamespaceKind {
		annotations := kubeObject.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[helmkube.ResourcePolicyAnno] = helmkube.KeepPolicy
		kubeObject.SetAnnotations(annotations)
	}

	// set label metadata on object to signal threeport agent
	labelled, err := kube.AddLabels(
		kubeObject,
		*p.HelmWorkloadDefinition.Name,
		*p.HelmWorkloadInstance.Name,
		*p.HelmWorkloadInstance.ID,
		agent.HelmWorkloadInstanceLabelKey,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to add label metadata in post rendering: %w", err)
	}

	return labelled, nil
}

// manifestNamespaces returns the names of the namespaces a release manifest
// declares.
func manifestNamespaces(manifest string) ([]string, error) {
	var namespaces []string
	for _, document := range releaseutil.SplitManifests(manifest) {
		// decode the document
		var object map[string]interface{}
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			return nil, fmt.Errorf("failed to decode release manifest: %w", err)
		}

		// keep the name of a namespace
		kubeObject := unstructured.Unstructured{Object: object}
		if object != nil && kubeObject.GetKind() == workload_util.NamespaceKind {
			namespaces = append(namespaces, kubeObject.GetName())
		}
	}
	sort.Strings(namespaces)

	return namespaces, nil
}
