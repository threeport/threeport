package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestDeleteBlockedWhileScheduling_Responds409 covers an instance that joins a
// namespace after the owner's delete was checked and before it is scheduled.
func TestDeleteBlockedWhileScheduling_Responds409(t *testing.T) {
	// store a namespace owner and its definition
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&api_v0.KubernetesWorkloadDefinition{},
		&api_v0.KubernetesWorkloadInstance{},
		&api_v0.AttachedObjectReference{},
	))
	require.NoError(t, db.Create(&api_v0.KubernetesWorkloadDefinition{
		Definition:   api_v0.Definition{Name: util.Ptr("workload")},
		YAMLDocument: util.Ptr("kind: ConfigMap"),
	}).Error)
	newInstance := func(name string, ownerID *uint) *api_v0.KubernetesWorkloadInstance {
		return &api_v0.KubernetesWorkloadInstance{
			Instance:                              api_v0.Instance{Name: &name},
			KubernetesRuntimeInstanceID:           util.Ptr(uint(1)),
			KubernetesWorkloadDefinitionID:        util.Ptr(uint(1)),
			NamespaceKubernetesWorkloadInstanceID: ownerID,
		}
	}
	owner := newInstance("owner", nil)
	require.NoError(t, db.Create(owner).Error)

	// join its namespace when the delete is about to be scheduled
	joined := false
	require.NoError(t, db.Callback().Update().Before("gorm:before_update").Register("join", func(tx *gorm.DB) {
		joined = true
		_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Create(newInstance("joined", owner.ID)).Error)
	}))

	// delete the owner
	recorder := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodDelete, "/", nil), recorder)
	c.SetParamNames("id")
	c.SetParamValues(fmt.Sprint(*owner.ID))
	handler := Handler{DB: db, Logger: zap.NewNop()}
	require.NoError(t, handler.DeleteKubernetesWorkloadInstance(c))

	// the client is told what blocks the delete
	require.True(t, joined)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), api_v0.ErrMsgDeleteBlocked)
}
