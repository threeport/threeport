package v0

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	api "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// helmNamespaceServer serves what creating and replacing a helm workload
// instance reads, and keeps the instance each write sends.
func helmNamespaceServer(
	t *testing.T,
	existing *api.HelmWorkloadInstance,
) (string, *api.HelmWorkloadInstance) {
	t.Helper()

	// answer each lookup by path
	written := &api.HelmWorkloadInstance{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet:
			_ = json.NewDecoder(r.Body).Decode(written)
			response := *written
			response.ID = util.Ptr(uint(3))
			response.CreatedAt = util.Ptr(time.Now())
			status := http.StatusOK
			if r.Method == http.MethodPost {
				status = http.StatusCreated
			}
			respondWithObjectStatus(t, w, response, status)
		case strings.HasPrefix(r.URL.Path, api.PathKubernetesRuntimeInstances):
			respondWithObject(t, w, api.KubernetesRuntimeInstance{
				Common:   api.Common{ID: util.Ptr(uint(2))},
				Instance: api.Instance{Name: util.Ptr("my-runtime")},
			})
		case strings.HasPrefix(r.URL.Path, api.PathHelmWorkloadDefinitions):
			respondWithObject(t, w, api.HelmWorkloadDefinition{
				Common:     api.Common{ID: util.Ptr(uint(1))},
				Definition: api.Definition{Name: util.Ptr("my-chart")},
			})
		case r.URL.Path == api.PathKubernetesWorkloadInstances+"/42",
			r.URL.Path == api.PathKubernetesWorkloadInstances:
			respondWithObject(t, w, api.KubernetesWorkloadInstance{
				Common:   api.Common{ID: util.Ptr(uint(42))},
				Instance: api.Instance{Name: util.Ptr("owner")},
			})
		case r.URL.Path == api.PathHelmWorkloadInstances && existing != nil:
			respondWithObject(t, w, *existing)
		default:
			http.Error(w, "unexpected request: "+r.URL.String(), http.StatusNotImplemented)
		}
	}))
	t.Cleanup(server.Close)

	return strings.TrimPrefix(server.URL, "http://"), written
}

// TestHelmWorkloadInstanceConfig_NamespaceOwner covers how a config names the
// instance whose namespace a chart is deployed into.
func TestHelmWorkloadInstanceConfig_NamespaceOwner(t *testing.T) {
	owner := &KubernetesWorkloadInstanceValues{Name: util.Ptr("owner")}
	newConfig := func(owner *KubernetesWorkloadInstanceValues) *HelmWorkloadInstanceConfig {
		return &HelmWorkloadInstanceConfig{
			HelmWorkloadInstance: HelmWorkloadInstanceValues{
				Name:                                util.Ptr("my-chart"),
				HelmWorkloadDefinition:              &HelmWorkloadDefinitionValues{Name: util.Ptr("my-chart")},
				NamespaceKubernetesWorkloadInstance: owner,
			},
		}
	}

	t.Run("create resolves the owner by name", func(t *testing.T) {
		endpoint, written := helmNamespaceServer(t, nil)
		created, err := newConfig(owner).Create(&http.Client{}, endpoint)
		require.NoError(t, err)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Equal(t, owner, created.HelmWorkloadInstance.NamespaceKubernetesWorkloadInstance)
	})

	t.Run("an owner with no name is rejected", func(t *testing.T) {
		err := newConfig(&KubernetesWorkloadInstanceValues{}).Validate()
		require.ErrorContains(t, err, "NamespaceKubernetesWorkloadInstance.Name")
	})

	t.Run("replace keeps the namespace and owner when the config leaves them out", func(t *testing.T) {
		endpoint, written := helmNamespaceServer(t, &api.HelmWorkloadInstance{
			Common:                                api.Common{ID: util.Ptr(uint(3))},
			Instance:                              api.Instance{Name: util.Ptr("my-chart")},
			KubernetesRuntimeInstanceID:           util.Ptr(uint(2)),
			HelmWorkloadDefinitionID:              util.Ptr(uint(1)),
			ReleaseNamespace:                      util.Ptr("owner-abc"),
			NamespaceKubernetesWorkloadInstanceID: util.Ptr(uint(42)),
		})
		replaced, err := newConfig(nil).Replace(&http.Client{}, endpoint, "my-chart")
		require.NoError(t, err)
		require.Equal(t, util.Ptr("owner-abc"), written.ReleaseNamespace)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Equal(t, owner, replaced.HelmWorkloadInstance.NamespaceKubernetesWorkloadInstance)
	})

	t.Run("get returns an error when the owner can't be read", func(t *testing.T) {
		// name an owner the server doesn't answer for
		endpoint, _ := helmNamespaceServer(t, &api.HelmWorkloadInstance{
			Common:                                api.Common{ID: util.Ptr(uint(3))},
			Instance:                              api.Instance{Name: util.Ptr("my-chart")},
			NamespaceKubernetesWorkloadInstanceID: util.Ptr(uint(43)),
		})
		_, err := newConfig(nil).Get(&http.Client{}, endpoint)
		require.ErrorContains(t, err, "with ID 43 that owns the namespace")
	})

	t.Run("a defined instance passes the owner to its instance", func(t *testing.T) {
		endpoint, written := helmNamespaceServer(t, nil)
		config := &HelmWorkloadConfig{HelmWorkload: HelmWorkloadValues{
			Name:                                util.Ptr("my-chart"),
			Repo:                                util.Ptr("https://charts.example.com"),
			Chart:                               util.Ptr("my-chart"),
			NamespaceKubernetesWorkloadInstance: owner,
		}}
		created, err := config.Create(&http.Client{}, endpoint)
		require.NoError(t, err)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Len(t, *created, 1)
		require.Equal(t, owner, (*created)[0].HelmWorkload.NamespaceKubernetesWorkloadInstance)
	})
}
