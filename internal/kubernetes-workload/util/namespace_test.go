package util

import (
	"net/http"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	apiserver "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestReleaseNamespaceQuery_IsAcceptedByBinder covers the query through the API
// server's own binder, which answers an unknown key with 400.  A rejected
// query would leave every delete that checks a namespace retrying.
func TestReleaseNamespaceQuery_IsAcceptedByBinder(t *testing.T) {
	// send the query to the binder
	request, err := http.NewRequest(
		http.MethodGet,
		api.PathHelmWorkloadInstances+"?"+releaseNamespaceQuery(7, "gateway-system"),
		nil,
	)
	require.NoError(t, err)
	var filter api.HelmWorkloadInstance
	require.NoError(t, apiserver.NewQueryBinder().Bind(&filter, echo.New().NewContext(request, nil)))

	// both fields narrow the page the API returns
	require.Equal(t, util.Ptr(uint(7)), filter.KubernetesRuntimeInstanceID)
	require.Equal(t, util.Ptr("gateway-system"), filter.ReleaseNamespace)
}
