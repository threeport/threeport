package v0

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/oracle/oci-go-sdk/v65/common"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"

	api_lib "github.com/threeport/threeport/pkg/api/lib/v0"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	auth "github.com/threeport/threeport/pkg/auth/v0"
	tpaws "github.com/threeport/threeport/pkg/aws/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// GetInClusterKubeClient creates a kubernetes clientset for an in cluster configuration
func GetInClusterKubeClient() (*kubernetes.Clientset, error) {
	kubeConfig, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}

	client, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return nil, err
	}

	return client, nil
}

// GetKubeClientForGroupNameVersion creates a kubernetes rest client for a given group name/version
func GetKubeClientForGroupNameVersion(groupName string, groupVersion string) (*rest.RESTClient, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("could not retrieve in cluster config: %w", err)
	}

	config := *cfg
	config.ContentConfig.GroupVersion = &schema.GroupVersion{Group: groupName, Version: groupVersion}
	config.APIPath = "/apis"
	config.NegotiatedSerializer = serializer.NewCodecFactory(scheme.Scheme)
	config.UserAgent = rest.DefaultKubernetesUserAgent()
	restClient, err := rest.UnversionedRESTClientFor(&config)
	if err != nil {
		return nil, fmt.Errorf("could not create kube rest client: %w", err)
	}

	return restClient, nil
}

// GetClient creates a dynamic client interface and rest mapper from a
// kubernetes cluster instance.
func GetClient(
	runtime *v0.KubernetesRuntimeInstance,
	callerRunsInControlPlane bool,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (dynamic.Interface, *meta.RESTMapper, error) {
	restConfig, err := GetRestConfig(
		runtime,
		callerRunsInControlPlane,
		threeportAPIClient,
		threeportAPIEndpoint,
		encryptionKey,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get REST config for kubernetes runtime instance: %w", err)
	}

	// create new dynamic client
	dynamicKubeClient, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create dynamic kube client: %w", err)
	}

	// build the discovery client from the rest config already computed above.
	// GetDiscoveryClient would call GetRestConfig a second time on the same runtime
	// pointer; if a token refresh occurred above, that pointer now holds the raw
	// (unencrypted) token and a second Decrypt call would fail.
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get discovery client for kube API: %w", err)
	}

	// the rest mapper allows us to determine resource types
	groupResources, err := restmapper.GetAPIGroupResources(discoveryClient)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get kube API group resources: %w", err)
	}
	mapper := restmapper.NewDiscoveryRESTMapper(groupResources)

	return dynamicKubeClient, &mapper, nil
}

// GetDiscoveryClient returns a new discovery client for a kubernetes cluster
// instance.
func GetDiscoveryClient(
	runtime *v0.KubernetesRuntimeInstance,
	callerRunsInControlPlane bool,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (*discovery.DiscoveryClient, error) {
	restConfig, err := GetRestConfig(
		runtime,
		callerRunsInControlPlane,
		threeportAPIClient,
		threeportAPIEndpoint,
		encryptionKey,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get REST config for kubernetes runtime instance: %w", err)
	}

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create new discovery client from rest config: %w", err)
	}

	return discoveryClient, nil
}

// HostsControlPlane reports whether the runtime is the cluster the control plane runs on.
func HostsControlPlane(runtime *v0.KubernetesRuntimeInstance) bool {
	// an unset flag is not the control plane host
	if runtime == nil {
		return false
	}
	if runtime.ThreeportControlPlaneHost == nil {
		return false
	}
	return *runtime.ThreeportControlPlaneHost
}

// serviceAccountCAFile is the CA certificate Kubernetes mounts in every pod
// for its service account, which verifies the cluster's own API server.  It
// is a variable so that tests can point it elsewhere.
var serviceAccountCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

// GetRestConfig takes a kubernetes runtime instance and returns a REST config
// for the kubernetes API.
func GetRestConfig(
	runtime *v0.KubernetesRuntimeInstance,
	callerRunsInControlPlane bool,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (*rest.Config, error) {
	// an in-cluster caller uses the service address and the stored credential.
	// the controller service account cannot install cluster objects.
	kubeAPIEndpoint := ""
	if runtime != nil && runtime.APIEndpoint != nil {
		kubeAPIEndpoint = *runtime.APIEndpoint
	}
	inCluster := HostsControlPlane(runtime) && callerRunsInControlPlane
	if inCluster {
		kubeAPIEndpoint = "https://kubernetes.default.svc.cluster.local"
	}
	if kubeAPIEndpoint == "" {
		return nil, errors.New("cannot get REST config without API endpoint")
	}

	// the CA the API's certificate is verified with: the one recorded on the
	// runtime, or none for an endpoint whose certificate a public CA signs,
	// such as a private GKE cluster's DNS endpoint, which the system's roots
	// verify.  The in-cluster address serves the cluster's own certificate,
	// so a runtime that records no CA is verified there with the pod's
	// service account CA.
	caCertificate := ""
	if runtime.CACertificate != nil {
		caCertificate = *runtime.CACertificate
	}
	caTLSConfig := rest.TLSClientConfig{CAData: []byte(caCertificate)}
	if inCluster && caCertificate == "" {
		caTLSConfig = rest.TLSClientConfig{CAFile: serviceAccountCAFile}
	}

	// OKE and GKE authenticate with a token minted per request rather than a
	// single bearer token persisted on the runtime instance record.  This
	// ensures each caller authenticates as its own identity: OKE tokens are
	// cheap local RSA signatures, and on GKE every controller pod has a distinct
	// Workload Identity principal, so a shared/persisted token would cause
	// callers to authenticate as whichever pod last refreshed it — leading to
	// intermittent, identity-dependent RBAC failures.
	if runtime.KubernetesRuntimeDefinitionID != nil {
		definition, err := client.GetKubernetesRuntimeDefinitionByID(
			threeportAPIClient,
			threeportAPIEndpoint,
			*runtime.KubernetesRuntimeDefinitionID,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to get kubernetes runtime definition: %w", err)
		}

		var tokenGenerator func() (string, error)
		switch *definition.InfraProvider {
		case v0.KubernetesRuntimeInfraProviderOKE:
			tokenGenerator, err = buildOKETokenGenerator(runtime, threeportAPIClient, threeportAPIEndpoint, encryptionKey)
			if err != nil {
				return nil, fmt.Errorf("failed to build OKE token generator: %w", err)
			}
		case v0.KubernetesRuntimeInfraProviderGKE:
			tokenGenerator, err = buildGKETokenGenerator(runtime, threeportAPIClient, threeportAPIEndpoint, encryptionKey)
			if err != nil {
				return nil, fmt.Errorf("failed to build GKE token generator: %w", err)
			}
		}

		if tokenGenerator != nil {
			return &rest.Config{
				Host:            kubeAPIEndpoint,
				TLSClientConfig: caTLSConfig,
				WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
					return &tokenRefreshTransport{base: rt, tokenGenerator: tokenGenerator}
				},
			}, nil
		}
	}

	// set tlsConfig according to authN type
	var restConfig rest.Config
	switch {
	case runtime.Certificate != nil && runtime.CertificateKey != nil:
		var keyData string
		if encryptionKey != "" {
			decryptedKey, err := encryption.Decrypt(encryptionKey, *runtime.CertificateKey)
			if err != nil {
				return nil, fmt.Errorf("failed to decrypt kubernetes runtime instance key: %w", err)
			}
			keyData = decryptedKey
		} else {
			keyData = *runtime.CertificateKey
		}
		tlsConfig := caTLSConfig
		tlsConfig.CertData = []byte(*runtime.Certificate)
		tlsConfig.KeyData = []byte(keyData)
		restConfig = rest.Config{
			Host:            kubeAPIEndpoint,
			TLSClientConfig: tlsConfig,
		}
	case runtime.ConnectionToken != nil:
		tlsConfig := caTLSConfig
		var bearerToken string
		if encryptionKey != "" {
			token, err := encryption.Decrypt(encryptionKey, *runtime.ConnectionToken)
			if err != nil {
				return nil, fmt.Errorf("failed to decrypt kubernetes runtime instance connection token: %w", err)
			}
			bearerToken = token
		} else {
			bearerToken = *runtime.ConnectionToken
		}
		restConfig = rest.Config{
			Host:            kubeAPIEndpoint,
			BearerToken:     bearerToken,
			TLSClientConfig: tlsConfig,
		}
		// if there is a connection token expiration, make sure that token is
		// not expired nor will it expire within 3 minutes
		if runtime.ConnectionTokenExpiration != nil {
			expiring, err := checkTokenExpiring(runtime)
			if err != nil {
				return nil, fmt.Errorf("failed to check connection token expiration: %w", err)
			}

			// if it is expired, or will within 3 minutes, get a new token
			if expiring {

				// check if KRD is set
				if runtime.KubernetesRuntimeDefinitionID == nil {
					return nil, errors.New("kubernetes runtime definition ID is not set, refresh token from config if bootstrapping a control plane")
				}

				// get kubernetes runtime definition
				definition, err := client.GetKubernetesRuntimeDefinitionByID(
					threeportAPIClient,
					threeportAPIEndpoint,
					*runtime.KubernetesRuntimeDefinitionID,
				)
				if err != nil {
					return nil, fmt.Errorf("failed to get kubernetes runtime definition by ID %d: %w", runtime.KubernetesRuntimeDefinitionID, err)
				}

				var config *rest.Config
				switch *definition.InfraProvider {
				case v0.KubernetesRuntimeInfraProviderEKS:
					if config, err = refreshEKSConnection(
						runtime,
						threeportAPIClient,
						threeportAPIEndpoint,
						encryptionKey,
					); err != nil {
						return nil, fmt.Errorf("failed to refresh connection token for EKS cluster: %w", err)
					}
					restConfig = *config
				default:
					return nil, fmt.Errorf("unable to refresh connection token for unsupported infra provider %s:", *definition.InfraProvider)
				}
			}
		}
	default:
		return nil, errors.New("did not find certificate, key pair or connection token - have no way to authenticate to kubernetes API")
	}

	return &restConfig, nil
}

// tokenRefreshTransport wraps an http.RoundTripper to inject a fresh bearer
// token on every outgoing request. Used during bootstrap when the threeport API
// is not yet available for the normal token refresh path.
type tokenRefreshTransport struct {
	base           http.RoundTripper
	tokenGenerator func() (string, error)
}

// RoundTrip generates a fresh token and sets the Authorization header before
// delegating to the underlying transport.
func (t *tokenRefreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.tokenGenerator()
	if err != nil {
		return nil, fmt.Errorf("failed to generate fresh token: %w", err)
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(req)
}

// buildOKETokenGenerator fetches OCI credentials from the threeport API and
// returns a closure that mints a fresh OKE bearer token on each call via
// util.GenerateOkeToken.
func buildOKETokenGenerator(
	runtime *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (func() (string, error), error) {
	okeRuntimeInstance, err := client.GetOciOkeKubernetesRuntimeInstanceByK8sRuntimeInst(
		threeportAPIClient,
		threeportAPIEndpoint,
		*runtime.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get OCI OKE kubernetes runtime instance: %w", err)
	}
	ociProvider, err := client.GetOciProviderByID(
		threeportAPIClient,
		threeportAPIEndpoint,
		*okeRuntimeInstance.OciProviderID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get OCI provider: %w", err)
	}
	decryptedPrivateKey, err := encryption.Decrypt(encryptionKey, *ociProvider.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt OCI provider private key: %w", err)
	}
	configProvider := common.NewRawConfigurationProvider(
		*ociProvider.TenancyOCID,
		*ociProvider.UserOCID,
		*ociProvider.DefaultRegion,
		*ociProvider.KeyFingerprint,
		decryptedPrivateKey,
		nil,
	)
	// reject a runtime that has no cluster
	clusterOCID := util.Deref(okeRuntimeInstance.ClusterOCID)
	if clusterOCID == "" {
		return nil, fmt.Errorf("OCI OKE runtime instance %s has no cluster OCID set", *okeRuntimeInstance.Name)
	}
	return func() (string, error) {
		token, _, err := util.GenerateOkeToken(clusterOCID, configProvider)
		return token, err
	}, nil
}

// GetClientWithTokenRefresh creates a dynamic client interface and rest mapper
// that automatically refreshes the bearer token on every request. This is used
// during bootstrap when the threeport API is not yet available to support the
// normal token refresh flow in GetRestConfig.
func GetClientWithTokenRefresh(
	runtime *v0.KubernetesRuntimeInstance,
	tokenGenerator func() (string, error),
) (dynamic.Interface, *meta.RESTMapper, error) {
	if runtime.APIEndpoint == nil {
		return nil, nil, errors.New("cannot create client without API endpoint")
	}

	// build rest config directly — skip GetRestConfig to avoid the API-based
	// token refresh path which requires a threeport API client not available
	// during bootstrap
	baseConfig := &rest.Config{
		Host: *runtime.APIEndpoint,
		TLSClientConfig: rest.TLSClientConfig{
			CAData: []byte(*runtime.CACertificate),
		},
		WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
			return &tokenRefreshTransport{
				base:           rt,
				tokenGenerator: tokenGenerator,
			}
		},
	}

	// create dynamic client
	dynamicKubeClient, err := dynamic.NewForConfig(baseConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create dynamic kube client: %w", err)
	}

	// create discovery client from a copy (NewForConfig mutates the config)
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(rest.CopyConfig(baseConfig))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create new discovery client from rest config: %w", err)
	}

	// the rest mapper allows us to determine resource types
	groupResources, err := restmapper.GetAPIGroupResources(discoveryClient)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get kube API group resources: %w", err)
	}
	mapper := restmapper.NewDiscoveryRESTMapper(groupResources)

	return dynamicKubeClient, &mapper, nil
}

// checkTokenExpiring checks the expiration datetime for a token.  It returns
// true if it is expired or will expire within 3 minutes.
func checkTokenExpiring(
	runtimeInstance *v0.KubernetesRuntimeInstance,
) (bool, error) {
	if runtimeInstance.ConnectionTokenExpiration == nil {
		return true, errors.New("runtime instance has no token expiration value set")
	}

	expiration := time.Now().Add(time.Minute * 3)
	expiring := runtimeInstance.ConnectionTokenExpiration.Before(expiration)

	return expiring, nil
}

// refreshEKSConnection retrieves a new EKS token when it expires.
func refreshEKSConnection(
	runtimeInstance *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (*rest.Config, error) {
	// get EKS runtime instance
	eksRuntimeInstance, err := client.GetAwsEksKubernetesRuntimeInstanceByK8sRuntimeInst(
		threeportAPIClient,
		threeportAPIEndpoint,
		*runtimeInstance.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get AWS EKS kubernetes runtime instance by kubernetes runtime instance ID %d: %w", runtimeInstance.ID, err)
	}

	// get AWS provider
	awsProvider, err := client.GetAwsProviderByID(
		threeportAPIClient,
		threeportAPIEndpoint,
		*eksRuntimeInstance.AwsProviderID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get AWS provider by ID %d: %w", *eksRuntimeInstance.AwsProviderID, err)
	}

	awsConfig, err := GetAwsConfigFromAwsProvider(encryptionKey, *eksRuntimeInstance.Region, awsProvider)
	if err != nil {
		return nil, fmt.Errorf("failed to create AWS config for EKS cluster token refresh: %w", err)
	}

	// get connection info from AWS
	eksClusterConn := tpaws.EksClusterConnectionInfo{ClusterName: *eksRuntimeInstance.Name}
	if err := eksClusterConn.Get(awsConfig); err != nil {
		return nil, fmt.Errorf("failed to get EKS cluster connection info for token refresh: %w", err)
	}

	// generate updated rest config
	restConfig := rest.Config{
		Host:        eksClusterConn.APIEndpoint,
		BearerToken: eksClusterConn.Token,
		TLSClientConfig: rest.TLSClientConfig{
			CAData: []byte(eksClusterConn.CACertificate),
		},
	}

	// update threeport API with new connection info
	runtimeInstance.CACertificate = &eksClusterConn.CACertificate
	runtimeInstance.ConnectionToken = &eksClusterConn.Token
	runtimeInstance.ConnectionTokenExpiration = &eksClusterConn.TokenExpiration
	// a field a controller sets is refused from a caller other than the
	// control plane; the update leaves it as it is stored
	refreshed := *runtimeInstance
	api_lib.OmitAbsentFields(&refreshed)
	_, err = client.UpdateKubernetesRuntimeInstance(
		threeportAPIClient,
		threeportAPIEndpoint,
		&refreshed,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to update kubernetes runtime instance kubernetes connection info: %w", err)
	}

	return &restConfig, nil
}

// buildGKETokenGenerator returns a closure that mints a fresh GKE bearer token
// on each call using the caller's Google Application Default Credentials.  The
// underlying token source caches and refreshes the token internally, so
// per-request calls are cheap and only contact the metadata server when the
// cached token is near expiry.
//
// Minting the token from the caller's own ADC — rather than reading a single
// bearer token persisted on the runtime instance record — ensures each
// controller authenticates to the GKE API as its own Workload Identity
// principal.  A shared, persisted token would take on the identity of whichever
// controller last refreshed it, causing intermittent RBAC failures for
// controllers whose grants differ from that identity's.  It also removes the
// write-back to the shared runtime instance row, eliminating a source of
// transaction contention.
//
// That per-controller identity is why ambient ADC is preferred where it applies:
// a stored GcpProvider credential is one identity shared by every controller, so
// it gives up the property above and is used only where ADC cannot stand in.
// Where it applies is a narrower question than whether it resolves, and
// gkeAuthSource - not this function - answers it.
func buildGKETokenGenerator(
	runtime *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (func() (string, error), error) {
	tokenSource, _, err := gkeAuthSource(
		runtime,
		threeportAPIClient,
		threeportAPIEndpoint,
		encryptionKey,
	)
	if err != nil {
		return nil, err
	}

	return func() (string, error) {
		token, err := tokenSource.Token()
		if err != nil {
			return "", fmt.Errorf("failed to get access token from Google: %w", err)
		}
		return token.AccessToken, nil
	}, nil
}

// GkeAuthSubject returns the identity this process presents to a managed GKE
// cluster: empty when it authenticates with ambient ADC, and the service
// account's email when it falls back to the provider's stored credentials.
//
// A managed cluster has to authorize the identity that actually arrives, and
// deciding that separately from how the token is minted lets the two disagree -
// binding an identity no request is made under, which reads as a correct install
// and leaves the controllers locked out. Both come from gkeAuthSource so they
// cannot.
//
// It is the control plane's identity, so only a controller can answer it: an
// operator's process acts as the person running it, and the empty identity
// it would return reads here as a Workload Identity principal it is not.
func GkeAuthSubject(
	runtime *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (string, error) {
	if gkeCaller == GkeCallerOperator {
		return "", errors.New("the identity a GKE cluster authorizes for the control plane is the control plane's, and an operator's process cannot present it")
	}

	_, subject, err := gkeAuthSource(
		runtime,
		threeportAPIClient,
		threeportAPIEndpoint,
		encryptionKey,
	)

	return subject, err
}

// GkeCaller is who a process authenticates to GKE clusters as, which decides
// where its Google credentials may come from.
type GkeCaller int

const (
	// GkeCallerController is a control plane component, running in a cluster
	// on behalf of the control plane. It is the default.
	GkeCallerController GkeCaller = iota

	// GkeCallerOperator is a person running a command, such as tptctl, with
	// their own Google credentials.
	GkeCallerOperator
)

// gkeCaller is who this process authenticates to GKE clusters as. It is
// declared once, by the program, before anything connects to a cluster.
var gkeCaller = GkeCallerController

// AuthenticateToGkeAsOperator declares this process an operator's: a command
// run by a person, whose own ambient Google credentials - a gcloud
// application-default login, or GOOGLE_APPLICATION_CREDENTIALS - are the
// identity it acts as on a GKE cluster, the way gcloud and kubectl use them.
//
// A program calls it once, at startup, before anything connects to a cluster.
// Nothing infers it from the environment: credentials resolving says nothing
// about who is running, and inferring it is how each earlier fix to this path
// broke a caller it did not consider. A program that does not call it is a
// controller, so a program that forgets is held to the narrower policy.
func AuthenticateToGkeAsOperator() {
	gkeCaller = GkeCallerOperator
}

// gkeAuthSource decides how this process authenticates to a GKE cluster, and
// returns both the token source and the identity it arrives as.
//
// The decision, for every caller at once:
//
//	caller      | hosted on GKE in the cluster's project | ambient credentials     | identity used
//	------------+----------------------------------------+-------------------------+------------------------
//	operator    | (not hosted)                           | resolve                 | ambient (the person's)
//	operator    | (not hosted)                           | do not resolve          | stored service account
//	controller  | yes                                    | Workload Identity       | ambient (its principal)
//	controller  | yes                                    | a credentials file      | stored service account
//	controller  | no: another project, EKS, OKE or kind  | any                     | stored service account
//
// Wherever the stored service account is the answer and the provider has none,
// it is an error naming that, rather than a token the cluster will refuse.
//
// An operator is a person running a command such as tptctl, declared by
// AuthenticateToGkeAsOperator. Their ambient credentials are their own identity
// - the one that created the cluster, and the one gcloud and kubectl act as -
// so they come first, whichever project or host is involved. A genesis control
// plane's GCP provider has no stored credentials at all, so for the commands
// that install, upgrade and tear one down, the person's are the only identity
// there is.
//
// A controller acts for the control plane, and only uses ambient credentials
// that are the identity the cluster was told to authorize: its own Workload
// Identity principal, on a control plane hosted on GKE in the same project as
// the managed cluster. Everywhere else the GCP provider's stored service
// account is used, even when ambient credentials resolve.
//
// Resolving is not the same question as being authorized, and google's
// DefaultTokenSource answers only the first - it has no notion of which cluster
// the token is for. It resolves from GOOGLE_APPLICATION_CREDENTIALS, a gcloud
// application-default login file or GCE metadata, any of which can be present
// on a control plane for reasons unrelated to this cluster, and it resolves
// unconditionally on a GKE-hosted control plane whatever project the managed
// cluster is in. Choosing on that alone leaves a working stored credential
// unused and fails against the cluster instead, far from the cause.
//
// Sameness of project is the condition rather than a proxy for one. The binding
// a managed cluster is given names the principal
// serviceAccount:PROJECT.svc.id.goog[NAMESPACE/NAME] of the control plane's
// Workload Identity pool, and a GKE API server authenticates pod tokens against
// its own project's pool. From another project, no request can arrive as that
// principal at all, so the binding authorizes nobody.
func gkeAuthSource(
	runtime *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
	encryptionKey string,
) (oauth2.TokenSource, string, error) {
	gcpProvider, err := runtimeGcpProvider(
		runtime,
		threeportAPIClient,
		threeportAPIEndpoint,
	)
	if err != nil {
		return nil, "", err
	}

	if gkeCaller == GkeCallerOperator {
		return operatorTokenSource(gcpProvider, encryptionKey)
	}

	ambientApplies, err := ambientIdentityReachesCluster(
		gcpProvider,
		threeportAPIClient,
		threeportAPIEndpoint,
	)
	if err != nil {
		return nil, "", err
	}
	if ambientApplies {
		tokenSource, err := ambientWorkloadIdentity(context.Background())
		if err == nil && tokenSource != nil {
			// this process arrives as its own Workload Identity principal,
			// which the caller names rather than an email
			return tokenSource, "", nil
		}
		// GKE-hosted in this cluster's project, yet this process does not
		// arrive as a Workload Identity principal - none is set up on the
		// host, or a credentials file stands in front of it. The stored
		// credential is the remaining identity, so try it rather than failing
		// with one available.
	}

	return gcpProviderTokenSource(gcpProvider, encryptionKey)
}

// operatorTokenSource returns the identity an operator acts as on a GKE
// cluster: their own ambient credentials, or the GCP provider's stored service
// account when they have none.
//
// The identity returned is the stored account's email when that is what is
// used, and empty for the person's own: an operator's identity is never one a
// cluster is told to authorize on the control plane's behalf.
func operatorTokenSource(
	gcpProvider *v0.GcpProvider,
	encryptionKey string,
) (oauth2.TokenSource, string, error) {
	credentials, err := ambientCredentials(context.Background())
	if err == nil {
		return credentials.TokenSource, "", nil
	}
	if gcpProvider.ServiceAccountCredentials == nil {
		return nil, "", fmt.Errorf(
			"no Google credentials to authenticate to this GKE cluster with: sign in with `gcloud auth application-default login`, or give the GCP provider service account credentials (%w)",
			err,
		)
	}

	return gcpProviderTokenSource(gcpProvider, encryptionKey)
}

// ambientCredentials resolves this process's ambient Google credentials:
// GOOGLE_APPLICATION_CREDENTIALS, a gcloud application-default login, or the
// metadata server. It is the one place they are read, so every decision about
// them is made on the same answer.
var ambientCredentials = func(ctx context.Context) (*google.Credentials, error) {
	return google.FindDefaultCredentials(ctx, auth.GcpOAuthScopes...)
}

// ambientWorkloadIdentity returns a token source for this process's own Workload
// Identity principal, or nil when its ambient credentials are not that.
func ambientWorkloadIdentity(ctx context.Context) (oauth2.TokenSource, error) {
	credentials, err := ambientCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if !credentialsAreWorkloadIdentity(credentials) {
		return nil, nil
	}

	return credentials.TokenSource, nil
}

// credentialsAreWorkloadIdentity reports whether resolved ambient credentials are
// the process's own Workload Identity principal.
//
// Google's resolution keeps the raw file bytes in JSON when it read a credentials
// file - GOOGLE_APPLICATION_CREDENTIALS, or a gcloud application-default login -
// and leaves it nil when the token comes from the metadata server, which on GKE
// is the only source that yields the pod's own principal.
//
// The distinction decides an identity, not just a source. A credentials file on
// a GKE-hosted control plane names some other service account, and that account
// is what arrives at the cluster - while the binding, told this is the Workload
// Identity path, names a principal nothing authenticates as. Both halves agree
// on an identity no request is made under, which is the failure this whole path
// is arranged to prevent.
func credentialsAreWorkloadIdentity(credentials *google.Credentials) bool {
	return credentials != nil && credentials.JSON == nil
}

// ambientIdentityReachesCluster reports whether this process's ambient Google
// credentials, if it has any, are an identity the managed cluster can authorize.
//
// That holds only when the control plane runs on GKE in the same project: a
// control plane hosted elsewhere presents no Workload Identity principal, so any
// ambient credential it holds is incidental to this cluster.
func ambientIdentityReachesCluster(
	gcpProvider *v0.GcpProvider,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
) (bool, error) {
	controlPlaneProject, err := ControlPlaneGkeProject(
		threeportAPIClient,
		threeportAPIEndpoint,
	)
	if err != nil {
		return false, fmt.Errorf("failed to determine the control plane's GCP project: %w", err)
	}
	if controlPlaneProject == "" {
		// not GKE-hosted: there is no Workload Identity principal to present
		return false, nil
	}
	if gcpProvider.ProjectID == nil {
		return false, errors.New("the GCP provider for this runtime has no project ID")
	}

	return controlPlaneProject == *gcpProvider.ProjectID, nil
}

// ControlPlaneGkeProject returns the GCP project of the cluster hosting the
// control plane, or an empty string when the control plane is not GKE-hosted.
//
// The project names the Workload Identity pool that principals the control
// plane's controllers present come from. It decides both how those controllers
// authenticate to a managed cluster and which principal that cluster is told to
// authorize, so the two come from here rather than being worked out separately.
func ControlPlaneGkeProject(
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
) (string, error) {
	instances, err := client.GetKubernetesRuntimeInstances(threeportAPIClient, threeportAPIEndpoint)
	if err != nil {
		return "", fmt.Errorf("failed to list kubernetes runtime instances: %w", err)
	}

	var hostInstance *v0.KubernetesRuntimeInstance
	for i := range *instances {
		if (*instances)[i].ThreeportControlPlaneHost != nil && *(*instances)[i].ThreeportControlPlaneHost {
			hostInstance = &(*instances)[i]
			break
		}
	}
	if hostInstance == nil {
		return "", errors.New("no control plane host kubernetes runtime instance found")
	}

	hostDefinition, err := client.GetKubernetesRuntimeDefinitionByID(
		threeportAPIClient,
		threeportAPIEndpoint,
		*hostInstance.KubernetesRuntimeDefinitionID,
	)
	if err != nil {
		return "", fmt.Errorf("failed to get control plane host runtime definition: %w", err)
	}

	// Only GKE-hosted control planes present Workload Identity principals to
	// managed clusters; for any other host provider there is no WI principal to
	// bind, so signal "not applicable" with an empty project.
	if hostDefinition.InfraProvider == nil ||
		*hostDefinition.InfraProvider != v0.KubernetesRuntimeInfraProviderGKE {
		return "", nil
	}

	// The project is read through the host's own GKE runtime instance rather
	// than the definition's InfraProviderAccountName, which a genesis install
	// never writes: CreateGenesisControlPlane builds the definition from a name
	// and a provider alone. Naming the provider that way would fail on every
	// control plane bootstrapped normally.
	gcpProvider, err := runtimeGcpProvider(
		hostInstance,
		threeportAPIClient,
		threeportAPIEndpoint,
	)
	if err != nil {
		return "", fmt.Errorf("failed to get the control plane host's GCP provider: %w", err)
	}
	if gcpProvider.ProjectID == nil {
		return "", errors.New("the control plane host's GCP provider has no project ID")
	}

	return *gcpProvider.ProjectID, nil
}

// runtimeGcpProvider returns the GCP provider that owns a kubernetes runtime
// instance.
func runtimeGcpProvider(
	runtime *v0.KubernetesRuntimeInstance,
	threeportAPIClient *http.Client,
	threeportAPIEndpoint string,
) (*v0.GcpProvider, error) {
	gkeRuntimeInstance, err := client.GetGcpGkeKubernetesRuntimeInstanceByK8sRuntimeInst(
		threeportAPIClient,
		threeportAPIEndpoint,
		*runtime.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get GCP GKE kubernetes runtime instance: %w", err)
	}
	gcpProvider, err := client.GetGcpProviderByID(
		threeportAPIClient,
		threeportAPIEndpoint,
		*gkeRuntimeInstance.GcpProviderID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get GCP provider: %w", err)
	}

	return gcpProvider, nil
}

// gcpProviderTokenSource builds a token source from the service account
// credentials stored on a GCP provider, and returns the account it
// authenticates as.
//
// The scopes include userinfo.email because the identity is the account's email:
// without it a token can be resolved by the account's numeric id instead, and a
// binding naming the email would authorize nobody.
func gcpProviderTokenSource(
	gcpProvider *v0.GcpProvider,
	encryptionKey string,
) (oauth2.TokenSource, string, error) {
	if gcpProvider.ServiceAccountCredentials == nil {
		return nil, "", errors.New(
			"the GCP provider for this runtime has no stored service account credentials, and no ambient Google credentials apply to this cluster: cannot authenticate to it",
		)
	}
	decryptedCredentials, err := encryption.Decrypt(encryptionKey, *gcpProvider.ServiceAccountCredentials)
	if err != nil {
		return nil, "", fmt.Errorf("failed to decrypt GCP provider service account credentials: %w", err)
	}
	credentials, err := google.CredentialsFromJSON(
		context.Background(),
		[]byte(decryptedCredentials),
		auth.GcpOAuthScopes...,
	)
	if err != nil {
		return nil, "", fmt.Errorf("failed to build Google credentials from the GCP provider: %w", err)
	}
	serviceAccountEmail, err := util.GcpServiceAccountEmail(decryptedCredentials)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read the GCP provider's service account: %w", err)
	}

	return credentials.TokenSource, serviceAccountEmail, nil
}

// GetAwsConfigFromAwsProvider returns an aws config from an aws account.
func GetAwsConfigFromAwsProvider(encryptionKey, region string, awsProvider *v0.AwsProvider) (*aws.Config, error) {
	accessKeyId := ""
	secretAccessKey := ""

	// if API keys are provided, decrypt and return aws config
	if awsProvider.AccessKeyID != nil && awsProvider.SecretAccessKey != nil {
		// decrypt access key id and secret access key
		aki, err := encryption.Decrypt(encryptionKey, *awsProvider.AccessKeyID)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt access key id: %w", err)
		}
		sak, err := encryption.Decrypt(encryptionKey, *awsProvider.SecretAccessKey)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt secret access key: %w", err)
		}
		accessKeyId = aki
		secretAccessKey = sak
	}

	// load aws config via API key credentials
	awsConfig, err := tpaws.LoadAwsConfigFromApiKeys(accessKeyId, secretAccessKey, region, "", "")
	if err != nil {
		return nil, fmt.Errorf("failed to create AWS config from API keys: %w", err)
	}

	// get caller identity
	svc := sts.NewFromConfig(*awsConfig)
	callerIdentity, err := svc.GetCallerIdentity(
		context.Background(),
		&sts.GetCallerIdentityInput{},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get caller identity: %w", err)
	}

	// if caller identity is an assumed role in the current AWS account,
	// return the default aws config. This will always be the case when
	// this function is called within a control plane hosted in EKS, as the
	// pod will be authenticated via IRSA to an IAM role.
	// https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html
	if strings.Contains(*callerIdentity.Arn, "assumed-role") &&
		*callerIdentity.Account == *awsProvider.AccountID {
		return awsConfig, nil
	}

	roleArn := ""
	externalId := ""

	// if a role arn is provided, use it
	if awsProvider.RoleArn != nil {
		roleArn = *awsProvider.RoleArn

		// if an external ID is provided with role arn, use it
		if awsProvider.ExternalId != nil {
			externalId = *awsProvider.ExternalId
		}
	}

	// construct aws config given values
	awsConfig, err = tpaws.LoadAwsConfigFromApiKeys(
		accessKeyId,
		secretAccessKey,
		region,
		roleArn,
		externalId,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create AWS config from API keys: %w", err)
	}

	return awsConfig, nil
}

// GetAwsProviderCredentialsFromAwsProvider returns the credentials a tool
// running in its own process, such as the Pulumi AWS provider, should
// authenticate with for an AwsProvider.  It resolves the same inputs as
// GetAwsConfigFromAwsProvider but hands back the long-lived credentials and
// the role to assume rather than an already-assumed config, so that the tool
// can renew them over an operation that outlasts a role session.
func GetAwsProviderCredentialsFromAwsProvider(
	encryptionKey string,
	awsProvider *v0.AwsProvider,
) (*tpaws.AwsProviderCredentials, error) {
	providerCredentials := tpaws.AwsProviderCredentials{}

	if awsProvider.AccessKeyID != nil && awsProvider.SecretAccessKey != nil {
		accessKeyId, err := encryption.Decrypt(encryptionKey, *awsProvider.AccessKeyID)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt access key id: %w", err)
		}
		secretAccessKey, err := encryption.Decrypt(encryptionKey, *awsProvider.SecretAccessKey)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt secret access key: %w", err)
		}
		providerCredentials.AccessKeyId = accessKeyId
		providerCredentials.SecretAccessKey = secretAccessKey
	}

	if awsProvider.RoleArn != nil {
		providerCredentials.AssumeRoleArn = *awsProvider.RoleArn
		if awsProvider.ExternalId != nil {
			providerCredentials.ExternalId = *awsProvider.ExternalId
		}
	}

	return &providerCredentials, nil
}
