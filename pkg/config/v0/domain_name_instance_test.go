package v0

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	util "github.com/threeport/threeport/pkg/util/v0"
)

func TestGetDomainNameInstanceName(t *testing.T) {
	t.Run("derived from workload instance and definition", func(t *testing.T) {
		values := DomainNameInstanceValues{
			Name:                       util.Ptr("ignored"),
			KubernetesWorkloadInstance: &KubernetesWorkloadInstanceValues{Name: util.Ptr("web")},
			DomainNameDefinition:       &DomainNameDefinitionValues{Name: util.Ptr("myDomain")},
		}
		assert.Equal(t, "web-my-domain", values.getDomainNameInstanceName())
	})

	t.Run("only name set, as in a delete by name", func(t *testing.T) {
		values := DomainNameInstanceValues{Name: util.Ptr("web-my-domain")}
		assert.Equal(t, "web-my-domain", values.getDomainNameInstanceName())
	})

	t.Run("nothing set", func(t *testing.T) {
		values := DomainNameInstanceValues{}
		assert.Equal(t, "", values.getDomainNameInstanceName())
	})
}

// domainNameDeleteServer serves a domain name definition named web-domain with
// ID 7, the given domain name instances, and kubernetes workload instance 3
// named web, and records each request.
func domainNameDeleteServer(t *testing.T, definitions, instances string) (string, *[]string) {
	t.Helper()
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v0/domain-name-definitions":
			_, _ = w.Write([]byte(`{"Data":` + definitions + `}`))
		case "/v0/domain-name-instances":
			_, _ = w.Write([]byte(`{"Data":` + instances + `}`))
		case "/v0/kubernetes-workload-instances/3":
			_, _ = w.Write([]byte(`{"Data":[{"ID":3,"Name":"web"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://"), &calls
}

func TestDomainNameConfig_ResolveWorkloadInstanceForDelete(t *testing.T) {
	definition := `[{"ID":7,"Name":"web-domain"}]`

	t.Run("one instance sets its workload instance", func(t *testing.T) {
		addr, calls := domainNameDeleteServer(t, definition,
			`[{"ID":9,"Name":"web-web-domain","DomainNameDefinitionID":7,"KubernetesWorkloadInstanceID":3}]`)
		config := DomainNameConfig{DomainName: DomainNameValues{Name: util.Ptr("web-domain")}}

		require.NoError(t, config.resolveWorkloadInstanceForDelete(http.DefaultClient, addr))
		require.NotNil(t, config.DomainName.KubernetesWorkloadInstance)
		assert.Equal(t, "web", *config.DomainName.KubernetesWorkloadInstance.Name)
		assert.Equal(t, []string{
			"GET /v0/domain-name-definitions?name=web-domain",
			"GET /v0/domain-name-instances?domainnamedefinitionid=7",
			"GET /v0/kubernetes-workload-instances/3",
		}, *calls)

		// the instance name derived for the delete is the stored one
		instance := DomainNameInstanceValues{
			Name:                       config.DomainName.Name,
			KubernetesWorkloadInstance: config.DomainName.KubernetesWorkloadInstance,
			DomainNameDefinition:       &DomainNameDefinitionValues{Name: config.DomainName.Name},
		}
		assert.Equal(t, "web-web-domain", instance.getDomainNameInstanceName())
	})

	t.Run("no instances leaves the config unchanged", func(t *testing.T) {
		addr, _ := domainNameDeleteServer(t, definition, `[]`)
		config := DomainNameConfig{DomainName: DomainNameValues{Name: util.Ptr("web-domain")}}

		require.NoError(t, config.resolveWorkloadInstanceForDelete(http.DefaultClient, addr))
		assert.Nil(t, config.DomainName.KubernetesWorkloadInstance)
	})

	t.Run("more than one instance is an error", func(t *testing.T) {
		addr, _ := domainNameDeleteServer(t, definition,
			`[{"ID":9,"KubernetesWorkloadInstanceID":3},{"ID":10,"KubernetesWorkloadInstanceID":4}]`)
		config := DomainNameConfig{DomainName: DomainNameValues{Name: util.Ptr("web-domain")}}

		err := config.resolveWorkloadInstanceForDelete(http.DefaultClient, addr)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "has 2 instances")
		assert.Contains(t, err.Error(), "tptctl delete domain-name-instance")
		assert.Nil(t, config.DomainName.KubernetesWorkloadInstance)
	})

	t.Run("definition not found leaves the config unchanged", func(t *testing.T) {
		addr, calls := domainNameDeleteServer(t, `[]`, `[]`)
		config := DomainNameConfig{DomainName: DomainNameValues{Name: util.Ptr("web-domain")}}

		require.NoError(t, config.resolveWorkloadInstanceForDelete(http.DefaultClient, addr))
		assert.Nil(t, config.DomainName.KubernetesWorkloadInstance)
		assert.Equal(t, []string{"GET /v0/domain-name-definitions?name=web-domain"}, *calls)
	})

	t.Run("a config with a workload instance is not looked up", func(t *testing.T) {
		addr, calls := domainNameDeleteServer(t, definition, `[]`)
		workload := &KubernetesWorkloadInstanceValues{Name: util.Ptr("other")}
		config := DomainNameConfig{DomainName: DomainNameValues{
			Name:                       util.Ptr("web-domain"),
			KubernetesWorkloadInstance: workload,
		}}

		require.NoError(t, config.resolveWorkloadInstanceForDelete(http.DefaultClient, addr))
		assert.Same(t, workload, config.DomainName.KubernetesWorkloadInstance)
		assert.Empty(t, *calls)
	})
}
