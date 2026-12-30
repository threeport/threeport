package cockroach

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"

	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	handlers "github.com/threeport/threeport/pkg/api-server/v0/handlers"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// These tests cover a create that the core API let through before an uninstall
// set UninstallStarted, and that reaches the database later. The uninstall drops
// the module's tables once it finds no objects, so it must find the object, or
// the create must be refused. A core object stands in for the module's.

// uninstallCreate runs a module's create the way its generated handler does,
// and calls pause at the given points of the first attempt. It returns the
// create's error and how many attempts it took.
func uninstallCreate(moduleApiName, objectName string, afterCheck, afterInsert func()) (error, int) {
	h := handlers.New(testDb, nil, nil, zap.NewNop())
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), httptest.NewRecorder())
	object := api_v0.DomainNameDefinition{
		Definition: api_v0.Definition{Name: util.Ptr(objectName)},
		Domain:     util.Ptr("example.com"),
		Zone:       util.Ptr("zone"),
		AdminEmail: util.Ptr("admin@example.com"),
	}

	attempts := 0
	result := h.WriteNotify(c, func(db *gorm.DB) (*apiserver_lib.Notification, error) {
		attempts++
		object.ID = nil
		if err := apiserver_lib.RefuseCreateDuringUninstall(db, moduleApiName); err != nil {
			return nil, err
		}
		if attempts == 1 && afterCheck != nil {
			afterCheck()
		}
		if err := db.Create(&object).Error; err != nil {
			return nil, err
		}
		if attempts == 1 && afterInsert != nil {
			afterInsert()
		}

		return nil, nil
	})

	return result.Error, attempts
}

// seedUninstallModule registers a module, and returns functions that do what the
// uninstall does: set UninstallStarted, and count the module's objects.
func seedUninstallModule(t *testing.T, name, objectName string) (start func() error, count func() (int64, error)) {
	t.Helper()
	moduleApi := api_v0.ModuleApi{Name: util.Ptr(name), Endpoint: util.Ptr("module.example:443")}
	db := testDb.Session(&gorm.Session{SkipHooks: true})
	require.NoError(t, db.Create(&moduleApi).Error)
	t.Cleanup(func() {
		assert.NoError(t, db.Unscoped().Delete(&moduleApi).Error)
		assert.NoError(t, db.Unscoped().Where("name = ?", objectName).Delete(&api_v0.DomainNameDefinition{}).Error)
	})

	start = func() error {
		return db.Model(&api_v0.ModuleApi{}).
			Where("id = ?", *moduleApi.ID).
			Update("uninstall_started", true).Error
	}
	count = func() (int64, error) {
		var found int64
		err := testDb.Model(&api_v0.DomainNameDefinition{}).Where("name = ?", objectName).Count(&found).Error

		return found, err
	}

	return start, count
}

// assertRefusedByUninstall checks for the 409 the handler answers.
func assertRefusedByUninstall(t *testing.T, err error) {
	t.Helper()
	var httpErr *util.HttpError
	require.True(t, errors.As(err, &httpErr), "want a refusal, got %v", err)
	assert.Equal(t, http.StatusConflict, httpErr.GetStatusCode())
	assert.Contains(t, httpErr.Error(), "is being uninstalled")
}

// TestACreateThatOutlivesTheUninstallCheckIsRefused covers a create that read the
// flag before it was set and inserts after the uninstall found no objects. The
// database aborts it, and the retry is refused.
func TestACreateThatOutlivesTheUninstallCheckIsRefused(t *testing.T) {
	const module, object = "outlives.example.com/outlives-module-api", "uninstall-outlives"
	start, count := seedUninstallModule(t, module, object)

	err, attempts := uninstallCreate(module, object, func() {
		assert.NoError(t, start())
		found, err := count()
		assert.NoError(t, err)
		assert.Zero(t, found, "the uninstall sees no objects")
	}, nil)

	assertRefusedByUninstall(t, err)
	assert.Equal(t, 2, attempts, "the first attempt is aborted and the second refused")
	found, err := count()
	require.NoError(t, err)
	assert.Zero(t, found, "nothing was created after the uninstall looked")
}

// TestACreateUnderWayWhenTheUninstallChecksIsNotMissed covers a create that has
// inserted and not committed when the uninstall looks. Either the uninstall
// finds the object or the create is refused.
func TestACreateUnderWayWhenTheUninstallChecksIsNotMissed(t *testing.T) {
	const module, object = "underway.example.com/underway-module-api", "uninstall-underway"
	start, count := seedUninstallModule(t, module, object)

	type looked struct {
		found int64
		err   error
	}
	result := make(chan looked, 1)
	createErr, _ := uninstallCreate(module, object, nil, func() {
		assert.NoError(t, start())
		go func() {
			found, err := count()
			result <- looked{found, err}
		}()
		// let the uninstall's read reach the uncommitted row
		time.Sleep(500 * time.Millisecond)
	})

	seen := <-result
	require.NoError(t, seen.err)
	if createErr == nil {
		assert.EqualValues(t, 1, seen.found, "the create committed, so the uninstall has to find it")
	} else {
		assertRefusedByUninstall(t, createErr)
	}
}

// TestCreatesOnAModuleDependOnItsUninstall covers the check on its own: a create
// passes when no uninstall is under way, and is refused once one starts or the
// module's registration is gone.
func TestCreatesOnAModuleDependOnItsUninstall(t *testing.T) {
	const module, object = "plain.example.com/plain-module-api", "uninstall-plain"
	start, count := seedUninstallModule(t, module, object)

	err, attempts := uninstallCreate(module, object, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, attempts)
	found, err := count()
	require.NoError(t, err)
	assert.EqualValues(t, 1, found)

	require.NoError(t, start())
	assertRefusedByUninstall(t, apiserver_lib.RefuseCreateDuringUninstall(testDb, module))

	var httpErr *util.HttpError
	err = apiserver_lib.RefuseCreateDuringUninstall(testDb, "gone.example.com/gone-module-api")
	require.True(t, errors.As(err, &httpErr), "got %v", err)
	assert.Equal(t, http.StatusConflict, httpErr.GetStatusCode())
}
