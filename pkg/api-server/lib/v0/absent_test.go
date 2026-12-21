package v0

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	lib "github.com/threeport/threeport/pkg/api/lib/v0"
	auth "github.com/threeport/threeport/pkg/auth/v0"
)

// absentWidget is an API object with a field a controller sets.
type absentWidget struct {
	Name        *string `validate:"optional"`
	ComponentID *uint   `validate:"absent"`
}

// registerAbsentWidget records absentWidget's tagged fields for objectType at
// version v0, as a generated REST API does for its objects at startup.
func registerAbsentWidget(t *testing.T, objectType string) {
	t.Helper()
	tagged := map[string]*FieldsByTag{
		string(lib.ValidateTag): {TagName: string(lib.ValidateTag)},
	}
	ParseStruct(string(lib.ValidateTag), reflect.ValueOf(new(absentWidget)), "", Translate, tagged)
	key := VersionObject{Version: "v0", Object: objectType}
	ObjectTaggedFields[key] = tagged[string(lib.ValidateTag)]
	t.Cleanup(func() { delete(ObjectTaggedFields, key) })
}

// absentRequest returns the context of a request whose body is body, whose
// route is path, and whose caller has the given organizational unit.
func absentRequest(path, body, organizationalUnit string) echo.Context {
	request := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	request = request.WithContext(lib.WithCaller(request.Context(), lib.CallerIdentity{
		CommonName:         "caller",
		OrganizationalUnit: organizationalUnit,
	}))
	c := echo.New().NewContext(request, httptest.NewRecorder())
	c.SetPath(path)

	return c
}

// TestOnlyTheControlPlaneUpdatesAnAbsentField covers a field tagged
// validate:"absent": a create that names it is refused for every caller, an
// update that names it is refused for a caller that is not the control plane,
// as tptctl is, and an update from the control plane passes, for a core object
// and for a module's.
func TestOnlyTheControlPlaneUpdatesAnAbsentField(t *testing.T) {
	registerAbsentWidget(t, "AbsentWidget")
	assert.Equal(t, []string{"ComponentID"}, ObjectTaggedFields[VersionObject{Version: "v0", Object: "AbsentWidget"}].Absent)
	assert.NotContains(t, ObjectTaggedFields[VersionObject{Version: "v0", Object: "AbsentWidget"}].Optional, "ComponentID")

	const core = "/v0/absent-widgets/:id"
	const module = "/widget.example.com/v0/absent-widgets/:id"
	body := `{"Name":"one","ComponentID":7}`

	for name, test := range map[string]struct {
		path      string
		extension bool
		update    bool
		ou        string
		allowed   bool
	}{
		"a create from the control plane":        {path: core, update: false, ou: auth.OUControlPlane},
		"an update from tptctl":                  {path: core, update: true, ou: ""},
		"an update from the control plane":       {path: core, update: true, ou: auth.OUControlPlane, allowed: true},
		"a module update from tptctl":            {path: module, extension: true, update: true, ou: ""},
		"a module update from the control plane": {path: module, extension: true, update: true, ou: auth.OUControlPlane, allowed: true},
		"a module create from the control plane": {path: module, extension: true, update: false, ou: auth.OUControlPlane},
	} {
		t.Run(name, func(t *testing.T) {
			status, err := PayloadCheck(absentRequest(test.path, body, test.ou), test.extension, test.update, "AbsentWidget", absentWidget{})
			if test.allowed {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Contains(t, err.Error(), ErrMsgUnsupportedFieldsNotAllowed)
			assert.Contains(t, err.Error(), "ComponentID")
		})
	}

	// assert a request the core API proxied for tptctl is refused although the
	// module sees the control plane as the peer
	proxied := absentRequest("/widget.example.com/v0/absent-widgets/:id", body, auth.OUControlPlane)
	proxied.SetRequest(proxied.Request().WithContext(lib.WithForwardedCaller(proxied.Request().Context(), lib.CallerIdentity{CommonName: "alice"})))
	status, err := PayloadCheck(proxied, true, true, "AbsentWidget", absentWidget{})
	require.Error(t, err)
	assert.Equal(t, http.StatusBadRequest, status)

	// assert a request that does not name the field is not affected
	_, err = PayloadCheck(absentRequest(core, `{"Name":"one"}`, ""), false, true, "AbsentWidget", absentWidget{})
	require.NoError(t, err)
}

// TestAReplaceKeepsAnAbsentFieldItDoesNotName covers a replace, which writes
// every field: a field a controller sets that the body leaves out keeps its
// stored value instead of being cleared, and one the control plane names takes
// the value it sends.
func TestAReplaceKeepsAnAbsentFieldItDoesNotName(t *testing.T) {
	registerAbsentWidget(t, "AbsentWidget")
	stored := uint(7)
	existing := absentWidget{ComponentID: &stored}
	name := "two"

	// assert a body without the field keeps the stored value
	updated := absentWidget{Name: &name}
	KeepUnnamedAbsentFields(absentRequest("/v0/absent-widgets/:id", `{"Name":"two"}`, ""), false, "AbsentWidget", &updated, existing)
	require.NotNil(t, updated.ComponentID)
	assert.Equal(t, uint(7), *updated.ComponentID)
	assert.Equal(t, "two", *updated.Name)

	// assert a body that names the field keeps the value it sends, a clear included
	updated = absentWidget{Name: &name}
	KeepUnnamedAbsentFields(absentRequest("/v0/absent-widgets/:id", `{"Name":"two","ComponentID":null}`, auth.OUControlPlane), false, "AbsentWidget", &updated, existing)
	assert.Nil(t, updated.ComponentID)

	// assert a body that names the field in another case keeps the value it
	// sends, as binding does
	updated = absentWidget{Name: &name}
	KeepUnnamedAbsentFields(absentRequest("/v0/absent-widgets/:id", `{"name":"two","componentid":null}`, auth.OUControlPlane), false, "AbsentWidget", &updated, existing)
	assert.Nil(t, updated.ComponentID)

	// assert the handler's order, payload check then bind then keep, keeps the
	// stored value: binding consumes the body the keep step reads
	c := absentRequest("/v0/absent-widgets/:id", `{"Name":"three"}`, "")
	c.Request().Method = http.MethodPut
	_, err := PayloadCheck(c, false, true, "AbsentWidget", existing)
	require.NoError(t, err)
	updated = absentWidget{}
	require.NoError(t, c.Bind(&updated))
	KeepUnnamedAbsentFields(c, false, "AbsentWidget", &updated, existing)
	require.NotNil(t, updated.ComponentID)
	assert.Equal(t, uint(7), *updated.ComponentID)
	assert.Equal(t, "three", *updated.Name)

	// assert a module route reads the same tagged fields
	updated = absentWidget{Name: &name}
	KeepUnnamedAbsentFields(absentRequest("/widget.example.com/v0/absent-widgets/:id", `{"Name":"two"}`, ""), true, "AbsentWidget", &updated, existing)
	require.NotNil(t, updated.ComponentID)
	assert.Equal(t, uint(7), *updated.ComponentID)
}
