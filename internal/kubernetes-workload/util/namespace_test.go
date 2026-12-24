package util

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"

	apiserver "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api "github.com/threeport/threeport/pkg/api/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestNamespaceUsedByAnotherWorkload_ReadsEveryPage covers a release that keeps
// the namespace and is on the second page the API returns.
func TestNamespaceUsedByAnotherWorkload_ReadsEveryPage(t *testing.T) {
	// the first page holds a release that is uninstalled
	const namespace = "shared"
	helmWorkloadInstance := func(id uint, deletionScheduled *time.Time) api.HelmWorkloadInstance {
		return api.HelmWorkloadInstance{
			Common:                      api.Common{ID: util.Ptr(id)},
			Instance:                    api.Instance{Name: util.Ptr("chart")},
			Reconciliation:              api.Reconciliation{DeletionScheduled: deletionScheduled},
			KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
			ReleaseNamespace:            util.Ptr(namespace),
		}
	}
	firstPage := apiserver.Response{Data: []apiserver.Object{helmWorkloadInstance(2, util.Ptr(time.Now()))}}
	firstPage.Meta.Pagination = apiserver.Pagination{HasMore: true, NextCursor: 2, QueryId: "query"}
	secondPage := apiserver.Response{Data: []apiserver.Object{helmWorkloadInstance(3, nil)}}

	// serve the second page to a request that carries the query ID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := firstPage
		if r.URL.Query().Get("queryid") != "" {
			page = secondPage
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(server.Close)
	kubeClient := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{{Version: "v1", Resource: "secrets"}: "SecretList"},
	)

	// the release on the second page is found
	used, err := NamespaceUsedByAnotherWorkload(
		&controller.Reconciler{
			APIClient: &http.Client{},
			APIServer: strings.TrimPrefix(server.URL, "http://"),
		},
		NamespaceWorkload{KubernetesRuntimeInstanceID: 1, KubernetesWorkloadInstanceID: 9},
		namespace,
		kubeClient,
	)
	require.NoError(t, err)
	require.True(t, used)
}
