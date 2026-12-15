package v0

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"reflect"

	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	api "github.com/threeport/threeport/pkg/api/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	SupportServicesOperatorImage = "ghcr.io/nukleros/support-services-operator:v0.13.1"

	// links the service account declared in the IngressComponent resource to
	// the IRSA role internal/provider creates for it on EKS.
	DNSManagerServiceAccountName     = "external-dns"
	DNSManagerServiceAccountNamepace = "nukleros-ingress-system"

	DNS01ChallengeServiceAccountName     = "cert-manager"
	DNS01ChallengeServiceAccountNamepace = "nukleros-certs-system"

	SecretsManagerServiceAccountName      = "external-secrets"
	SecretsManagerServiceAccountNamespace = "nukleros-secrets-system"

	// links the service account used by the EBS CSI driver to the IRSA role
	// internal/provider creates for it on EKS.
	StorageManagerServiceAccountName      = "ebs-csi-controller-sa"
	StorageManagerServiceAccountNamespace = "kube-system"

	// links the service account used by the cluster autoscaler installation to
	// the IRSA role internal/provider creates for it on EKS.
	ClusterAutoscalerServiceAccountName = "cluster-autoscaler"
	ClusterAutoscalerNamespace          = "kube-system"

	// the deployments and CRD named here are what the installs in this package
	// create, and what the checks that guard those installs look up
	ClusterAutoscalerDeployName               = "cluster-autoscaler"
	ClusterAutoscalerClusterRoleName          = "cluster-autoscaler"
	SupportServicesOperatorDeployName         = "support-services-operator-controller-manager"
	SupportServicesOperatorManagerBindingName = "support-services-operator-manager-rolebinding"
	ThreeportCertManagerCRDName               = "certificatescomponents.platform.addons.nukleros.io"

	supportServicesOperatorNamespace = "support-services-operator-system"
	supportServicesOperatorImage     = "controller:latest"

	// SupportServicesName is the object the nginx component joins.
	SupportServicesName = "threeport-support-services"

	// SupportServicesCloudLocal is the cloud value for a cluster with no cloud iam role.
	SupportServicesCloudLocal = "local"

	// SupportServicesCloudGoogle is the cloud value for a gke cluster.
	SupportServicesCloudGoogle = "google"

	// SupportServicesCloudAWS is the cloud value for an eks cluster.
	SupportServicesCloudAWS = "aws"

	// the SupportServices platform values; the custom resource rejects google with kind
	supportServicesPlatformKind = "kind"
	supportServicesPlatformGKE  = "gke"
	supportServicesPlatformEKS  = "eks"
)

// KeepSourceNamespace reports the namespace the shared support-services operator runs in.
// Deleting it removes the operator for every control plane on the cluster.
func KeepSourceNamespace(namespace string) bool {
	// keep the namespace the operator deployment is installed into
	return namespace == RuntimeNamespace
}

// ThreeportCRDNames are the custom resource definitions InstallThreeportCRDs
// creates. The install and the check that guards it read the same list, so a CRD
// added to one is not missed by the other - and a check that missed one would
// report a cluster ready while the support services operator install that
// depends on it is still absent.
func ThreeportCRDNames() []string {
	// return the definitions the embedded install manifest registers
	return []string{
		"autoscalingcomponents.platform.addons.nukleros.io",
		"certificatescomponents.platform.addons.nukleros.io",
		"databasecomponents.application.addons.nukleros.io",
		"ingresscomponents.platform.addons.nukleros.io",
		"secretscomponents.platform.addons.nukleros.io",
		"servicemeshcomponents.platform.addons.nukleros.io",
		"storagecomponents.platform.addons.nukleros.io",
		"supportservices.setup.addons.nukleros.io",
	}
}

//go:embed assets/support-services-operator.yaml
var supportServicesOperatorYAML embed.FS

// InstallThreeportCRDs installs the support-services custom resource definitions.
func InstallThreeportCRDs(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) error {
	objects, err := supportServicesOperatorObjects(ControlPlaneNamespace)
	if err != nil {
		return err
	}

	// custom resource definitions have to exist before the operator deployment
	for _, object := range objects {
		if object.GetKind() != "CustomResourceDefinition" {
			continue
		}
		if _, err := kube.CreateResource(object, kubeClient, *mapper); err != nil {
			return fmt.Errorf("failed to install support services CRD %s: %w", object.GetName(), err)
		}
	}

	return nil
}

// InstallEksThreeportSystemServices installs the support services CRDs and operator.
// clusterName is the EKS cluster's name, region its AWS region and
// kubernetesVersion its minor version, such as "1.36", for the cluster
// autoscaler.
func InstallEksThreeportSystemServices(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	clusterName string,
	accountID string,
	region string,
	kubernetesVersion string,
	namespace string,
	controlPlaneName string,
) error {
	// install the definitions, then the operator that reconciles them
	if err := InstallThreeportCRDs(kubeClient, mapper); err != nil {
		return err
	}
	if err := InstallThreeportSupportServicesOperator(
		kubeClient,
		mapper,
		SupportServicesCloudAWS,
		namespace,
		controlPlaneName,
	); err != nil {
		return err
	}

	// the autoscaler is not part of the operator manifest
	return installEksClusterAutoscaler(kubeClient, mapper, clusterName, accountID, region, kubernetesVersion)
}

// SupportServicesCloud maps an infra provider to a SupportServices cloud value.
// The custom resource accepts only local, google, and aws.
func SupportServicesCloud(infraProvider api.KubernetesRuntimeInfraProvider) string {
	// map the provider onto a value the custom resource accepts
	switch infraProvider {
	case api.KubernetesRuntimeInfraProviderEKS:
		return SupportServicesCloudAWS
	case api.KubernetesRuntimeInfraProviderGKE:
		return SupportServicesCloudGoogle
	default:
		// local makes the operator publish the nginx node port
		return SupportServicesCloudLocal
	}
}

// SupportServicesOperatorOwner returns the control plane named on the operator's manager binding.
// A missing binding returns an empty name and false.
func SupportServicesOperatorOwner(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) (string, bool, error) {
	// read the cluster role binding the operator's manager uses
	binding, found, err := resourceInstalled(
		kubeClient,
		mapper,
		"rbac.authorization.k8s.io",
		"v1",
		"ClusterRoleBinding",
		"",
		SupportServicesOperatorManagerBindingName,
	)
	if err != nil {
		return "", false, fmt.Errorf("failed to read the support services operator binding: %w", err)
	}
	if !found {
		return "", false, nil
	}

	return binding.GetLabels()[LabelControlPlane], true, nil
}

// MayUpdateSupportServicesOperator reports whether controlPlaneName may install the operator.
// A missing binding may be claimed. Another name, or no name, may not.
func MayUpdateSupportServicesOperator(controlPlaneName, owner string, found bool) (bool, error) {
	// an unlabeled install would have no control plane that may update it
	if controlPlaneName == "" {
		return false, errors.New("support services operator control plane name must be set")
	}
	if !found {
		return true, nil
	}

	return owner == controlPlaneName, nil
}

// RecordSupportServicesOperatorReplacement names the replacement on the operator binding.
// A binding named for another control plane, or for none, is left as it is.
func RecordSupportServicesOperatorReplacement(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	fromName string,
	toName string,
) error {
	// an empty replacement would clear the control plane that may update the operator
	if toName == "" {
		return errors.New("support services operator control plane name must be set")
	}

	// read the control plane the binding already names
	binding, found, err := resourceInstalled(
		kubeClient,
		mapper,
		"rbac.authorization.k8s.io",
		"v1",
		"ClusterRoleBinding",
		"",
		SupportServicesOperatorManagerBindingName,
	)
	if err != nil {
		return fmt.Errorf("failed to read the support services operator binding: %w", err)
	}
	if !found {
		return nil
	}
	owner := binding.GetLabels()[LabelControlPlane]
	if owner == "" || owner == toName || owner != fromName {
		return nil
	}

	// name the replacement, and leave the subject alone
	labels := binding.GetLabels()
	labels[LabelControlPlane] = toName
	binding.SetLabels(labels)
	if _, err := kube.CreateOrUpdateResource(binding, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to record the support services operator owner: %w", err)
	}

	return nil
}

// InstallThreeportSupportServicesOperator installs the support services operator.
// A binding named for another control plane is left as it is.
func InstallThreeportSupportServicesOperator(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	cloud string,
	namespace string,
	controlPlaneName string,
) error {
	// leave a binding this control plane does not own
	owner, found, err := SupportServicesOperatorOwner(kubeClient, mapper)
	if err != nil {
		return err
	}
	mayUpdate, err := MayUpdateSupportServicesOperator(controlPlaneName, owner, found)
	if err != nil {
		return err
	}
	if !mayUpdate {
		return nil
	}

	// install the operator, then the support services object
	objects, err := supportServicesOperatorObjects(namespace)
	if err != nil {
		return err
	}

	// update the definitions first, so an operator upgrade gets the schema it reconciles
	for _, object := range objects {
		if object.GetKind() != "CustomResourceDefinition" {
			continue
		}
		if _, err := kube.CreateOrUpdateResource(object, kubeClient, *mapper); err != nil {
			return fmt.Errorf("failed to update support services CRD %s: %w", object.GetName(), err)
		}
	}

	// create the operator namespace from the manifest
	for _, object := range objects {
		if object.GetKind() == "CustomResourceDefinition" {
			continue
		}
		if object.GetKind() == "Namespace" {
			if _, err := kube.CreateResource(object, kubeClient, *mapper); err != nil && !kubeerr.IsAlreadyExists(err) {
				return fmt.Errorf("failed to install support services operator namespace: %w", err)
			}
			continue
		}
		if object.GetKind() == "Deployment" {
			if err := installDeployment(object, kubeClient, mapper); err != nil {
				return fmt.Errorf("failed to install support services operator deployment: %w", err)
			}
			continue
		}
		// an existing cluster role is updated so its rules match this manifest
		install := kube.CreateResource
		if object.GetKind() == "ClusterRole" || object.GetKind() == "ClusterRoleBinding" {
			install = kube.CreateOrUpdateResource
		}
		if object.GetKind() == "ClusterRoleBinding" && object.GetName() == SupportServicesOperatorManagerBindingName {
			// name the control plane that may update this operator
			labels := object.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			labels[LabelControlPlane] = controlPlaneName
			object.SetLabels(labels)
		}
		if _, err := install(object, kubeClient, *mapper); err != nil {
			return fmt.Errorf("failed to install support services operator object %s: %w", object.GetName(), err)
		}
	}

	supportServices := supportServicesObject(cloud)
	if _, err := kube.CreateResource(supportServices, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to create SupportServices object: %w", err)
	}

	// CreateResource leaves an existing object as it is, so set the platform on one from an older operator
	return setSupportServicesPlatform(cloud, kubeClient, mapper)
}

// supportServicesPlatform maps a cloud value onto the platform the operator runs on.
func supportServicesPlatform(cloud string) string {
	// the platform picks the istio-cni and storage settings for that kubernetes distribution
	switch cloud {
	case SupportServicesCloudGoogle:
		return supportServicesPlatformGKE
	case SupportServicesCloudAWS:
		return supportServicesPlatformEKS
	default:
		return supportServicesPlatformKind
	}
}

// setSupportServicesPlatform sets the platform on a SupportServices object that has none.
// An object created before the operator had the field gets the kind default, which a gke cluster may not use.
func setSupportServicesPlatform(cloud string, kubeClient dynamic.Interface, mapper *meta.RESTMapper) error {
	// read the object the cluster already has
	existing, err := kube.GetResource(
		"setup.addons.nukleros.io",
		"v1alpha1",
		"SupportServices",
		"",
		SupportServicesName,
		kubeClient,
		*mapper,
	)
	if err != nil {
		return fmt.Errorf("failed to get SupportServices object: %w", err)
	}

	// keep a platform someone chose; the api server reads a missing one as the kind default
	platform, _, err := unstructured.NestedString(existing.Object, "spec", "platform")
	if err != nil {
		return fmt.Errorf("failed to read SupportServices platform: %w", err)
	}
	if platform != "" && platform != supportServicesPlatformKind {
		return nil
	}
	want := supportServicesPlatform(cloud)
	if platform == want {
		return nil
	}
	if err := unstructured.SetNestedField(existing.Object, want, "spec", "platform"); err != nil {
		return fmt.Errorf("failed to set SupportServices platform: %w", err)
	}
	if _, err := kube.CreateOrUpdateResource(existing, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to update SupportServices platform: %w", err)
	}

	return nil
}

// supportServicesObject returns the SupportServices custom resource for a cloud.
func supportServicesObject(cloud string) *unstructured.Unstructured {
	// set the cloud the operator uses for the load balancer
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "setup.addons.nukleros.io/v1alpha1",
			"kind":       "SupportServices",
			"metadata": map[string]interface{}{
				"name": SupportServicesName,
			},
			"spec": map[string]interface{}{
				"tier":                     "development",
				"defaultIngressController": "nginx",
				"cloud":                    cloud,
				"platform":                 supportServicesPlatform(cloud),
			},
		},
	}
}

// deploymentGoneAttempts bounds how many times to read a deleted deployment.
var deploymentGoneAttempts = 120

// deploymentGoneWaitSeconds sets the pause between those reads.
var deploymentGoneWaitSeconds = 1

// installDeployment applies a deployment, replacing it when the selector changed.
// A deployment selector is immutable, so the v0.4 operator cannot be updated in place.
func installDeployment(object *unstructured.Unstructured, kubeClient dynamic.Interface, mapper *meta.RESTMapper) error {
	// read the deployment that is already installed
	existing, err := kube.GetResource(
		object.GroupVersionKind().Group,
		object.GroupVersionKind().Version,
		object.GetKind(),
		object.GetNamespace(),
		object.GetName(),
		kubeClient,
		*mapper,
	)
	if err != nil && !kubeerr.IsNotFound(err) {
		return fmt.Errorf("failed to get deployment %s: %w", object.GetName(), err)
	}

	// delete it when the selector does not match this manifest
	replaced := false
	if err == nil {
		existingSelector, _, _ := unstructured.NestedMap(existing.Object, "spec", "selector")
		desiredSelector, _, _ := unstructured.NestedMap(object.Object, "spec", "selector")
		if !reflect.DeepEqual(existingSelector, desiredSelector) {
			if err := kube.DeleteResource(object, kubeClient, *mapper); err != nil {
				return fmt.Errorf("failed to replace deployment %s: %w", object.GetName(), err)
			}
			replaced = true
		}
	}
	if replaced {
		if err := waitForDeploymentGone(object, kubeClient, mapper); err != nil {
			return err
		}
		if _, err := kube.CreateResource(object, kubeClient, *mapper); err != nil {
			return fmt.Errorf("failed to apply deployment %s: %w", object.GetName(), err)
		}
		return nil
	}

	// apply the manifest
	if _, err := kube.CreateOrUpdateResource(object, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to apply deployment %s: %w", object.GetName(), err)
	}

	return nil
}

// waitForDeploymentGone returns when Get cannot find the deployment.
func waitForDeploymentGone(object *unstructured.Unstructured, kubeClient dynamic.Interface, mapper *meta.RESTMapper) error {
	// read the deployment until Get cannot find it
	return util.Retry(deploymentGoneAttempts, deploymentGoneWaitSeconds, func() error {
		_, err := kube.GetResource(
			object.GroupVersionKind().Group,
			object.GroupVersionKind().Version,
			object.GetKind(),
			object.GetNamespace(),
			object.GetName(),
			kubeClient,
			*mapper,
		)
		if kubeerr.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("deployment %s is still present", object.GetName())
	})
}

// supportServicesOperatorObjects decodes the embedded install manifest.
func supportServicesOperatorObjects(namespace string) ([]*unstructured.Unstructured, error) {
	raw, err := supportServicesOperatorYAML.ReadFile("assets/support-services-operator.yaml")
	if err != nil {
		return nil, fmt.Errorf("failed to read support services operator manifest: %w", err)
	}

	var objects []*unstructured.Unstructured
	for _, doc := range bytes.Split(raw, []byte("\n---\n")) {
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		var object map[string]interface{}
		if err := yaml.Unmarshal(doc, &object); err != nil {
			return nil, fmt.Errorf("failed to decode support services operator manifest: %w", err)
		}
		if object == nil {
			continue
		}
		prepared := prepareSupportServicesOperatorObject(object, namespace)
		if prepared == nil {
			continue
		}
		objects = append(objects, &unstructured.Unstructured{Object: prepared})
	}

	return objects, nil
}

// prepareSupportServicesOperatorObject sets the namespace and the controller image.
func prepareSupportServicesOperatorObject(object map[string]interface{}, namespace string) map[string]interface{} {
	kind, _ := object["kind"].(string)
	if kind == "Namespace" {
		rewriteNamespace(object, namespace)
		return object
	}
	rewriteNamespace(object, namespace)
	if kind == "Deployment" {
		setManagerImage(object)
	}
	return object
}

// rewriteNamespace writes the control plane namespace onto each object.
func rewriteNamespace(value interface{}, namespace string) {
	switch typed := value.(type) {
	case map[string]interface{}:
		for key, child := range typed {
			if text, ok := child.(string); ok && text == supportServicesOperatorNamespace {
				typed[key] = namespace
				continue
			}
			rewriteNamespace(child, namespace)
		}
	case []interface{}:
		for _, child := range typed {
			rewriteNamespace(child, namespace)
		}
	}
}

// setManagerImage sets the controller container image.
func setManagerImage(object map[string]interface{}) {
	containers, found, err := unstructured.NestedSlice(object, "spec", "template", "spec", "containers")
	if err != nil || !found {
		return
	}
	for _, container := range containers {
		typed, ok := container.(map[string]interface{})
		if !ok {
			continue
		}
		if typed["image"] == supportServicesOperatorImage {
			typed["image"] = SupportServicesOperatorImage
		}
	}
	_ = unstructured.SetNestedSlice(object, containers, "spec", "template", "spec", "containers")
}
