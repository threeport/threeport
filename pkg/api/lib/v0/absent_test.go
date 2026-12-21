package v0_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	lib "github.com/threeport/threeport/pkg/api/lib/v0"
	api "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestALoadedObjectWrittenBackOmitsTheFieldsAControllerSets covers a caller
// that loads an object and writes it back: the fields a controller sets are
// left out of the body, including the ones an embedded type declares, and
// every other field is kept.
func TestALoadedObjectWrittenBackOmitsTheFieldsAControllerSets(t *testing.T) {
	id := uint(7)

	runtime := &api.KubernetesRuntimeInstance{
		Instance:                        api.Instance{Name: util.Ptr("dev")},
		IngressComponentInstanceID:      &id,
		CertificatesComponentInstanceID: &id,
		SecretsComponentInstanceID:      &id,
		DatabaseComponentInstanceID:     &id,
		StorageComponentInstanceID:      &id,
	}
	lib.OmitAbsentFields(runtime)
	assert.Equal(t, "dev", util.DerefString(runtime.Name))
	assert.Nil(t, runtime.IngressComponentInstanceID)
	assert.Nil(t, runtime.CertificatesComponentInstanceID)
	assert.Nil(t, runtime.SecretsComponentInstanceID)
	assert.Nil(t, runtime.DatabaseComponentInstanceID)
	assert.Nil(t, runtime.StorageComponentInstanceID)

	// the gateway declares its ids through embedded types
	gateway := &api.GatewayInstance{Instance: api.Instance{Name: util.Ptr("web")}}
	gateway.IngressComponentInstanceID = &id
	gateway.CertificatesComponentInstanceID = &id
	lib.OmitAbsentFields(gateway)
	body, err := util.MarshalObject(gateway)
	require.NoError(t, err)
	var sent map[string]any
	require.NoError(t, json.Unmarshal(body, &sent))
	assert.NotContains(t, sent, "IngressComponentInstanceID")
	assert.NotContains(t, sent, "CertificatesComponentInstanceID")
	assert.Equal(t, "web", sent["Name"])

	secret := &api.SecretInstance{}
	secret.SecretsComponentInstanceID = &id
	lib.OmitAbsentFields(secret)
	assert.Nil(t, secret.SecretsComponentInstanceID)

	// a nil or non-pointer value is left alone
	lib.OmitAbsentFields(nil)
	lib.OmitAbsentFields(api.KubernetesRuntimeInstance{})
}
