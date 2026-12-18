package handlers

import (
	"encoding/json"
	"errors"
	"fmt"

	echo "github.com/labstack/echo/v4"
	zap "go.uber.org/zap"
	"gorm.io/datatypes"
	gorm "gorm.io/gorm"

	notif "github.com/threeport/threeport/internal/secret/notif"
	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	notifications "github.com/threeport/threeport/pkg/notifications/v0"
	util_v0 "github.com/threeport/threeport/pkg/util/v0"
)

func (h *Handler) AddSecretDefinitionMiddleware() []echo.MiddlewareFunc {
	return []echo.MiddlewareFunc{
		h.CustomAddSecretDefinition,
	}
}

func (h *Handler) GetSecretDefinitionMiddleware() []echo.MiddlewareFunc {
	return []echo.MiddlewareFunc{}
}

func (h *Handler) PatchSecretDefinitionMiddleware() []echo.MiddlewareFunc {
	return []echo.MiddlewareFunc{}
}

func (h *Handler) PutSecretDefinitionMiddleware() []echo.MiddlewareFunc {
	return []echo.MiddlewareFunc{}
}

func (h *Handler) DeleteSecretDefinitionMiddleware() []echo.MiddlewareFunc {
	return []echo.MiddlewareFunc{}
}

// @Summary adds a new secret definition and encrypts secret data before
// transmitting via NATS.
// @Description Add a new secret definition to the Threeport database.
// @ID add-secretDefinition
// @Accept json
// @Produce json
// @Param secretDefinition body v0.SecretDefinition true "SecretDefinition object"
// @Success 201 {object} v0.Response "Created"
// @Failure 400 {object} v0.Response "Bad Request"
// @Failure 500 {object} v0.Response "Internal Server Error"
// @Router /v0/secret-definitions [POST]
func (h Handler) CustomAddSecretDefinition(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		objectType := v0.ObjectTypeSecretDefinition
		fullyQualifiedType := new(v0.SecretDefinition).GetFullyQualifiedType()
		var secretDefinition v0.SecretDefinition

		// check for empty payload, unsupported fields, GORM Model fields, optional associations, etc.
		if id, err := apiserver_lib.PayloadCheck(c, false, false, objectType, secretDefinition); err != nil {
			h.Logger.Error("handler error: error performing payload check", zap.Error(err))
			return apiserver_lib.ResponseStatusErr(id, c, nil, errors.New(err.Error()), fullyQualifiedType)
		}

		if err := c.Bind(&secretDefinition); err != nil {
			h.Logger.Error("handler error: error binding object", zap.Error(err))
			return apiserver_lib.ResponseStatusBindErr(c, nil, err, fullyQualifiedType)
		}

		// check for missing required fields
		if id, err := apiserver_lib.ValidateBoundData(c, secretDefinition, objectType); err != nil {
			h.Logger.Error("handler error: error validating bound data", zap.Error(err))
			return apiserver_lib.ResponseStatusErr(id, c, nil, errors.New(err.Error()), fullyQualifiedType)
		}

		// create copy of Data field in memory, as it is not persisted and is
		// set to nil by the BeforeCreate hook
		data := secretDefinition.Data

		// encrypt sensitive values before anything is written, so a failure
		// here leaves no secret definition behind
		encryptionKey, err := encryption.KeyFromEnv()
		if err != nil {
			return err
		}

		// define the secret name and value
		var secretData map[string]string
		if err := json.Unmarshal([]byte(*data), &secretData); err != nil {
			return fmt.Errorf("failed to unmarshal secret data")
		}

		// encrypt the secret data's values
		encryptedDataMap, err := encryption.EncryptStringMap(encryptionKey, secretData)
		if err != nil {
			return fmt.Errorf("failed to encrypt secret data")
		}

		// marshal back to json
		marshaledJson, err := json.Marshal(encryptedDataMap)
		if err != nil {
			return fmt.Errorf("failed to marshal encrypted secret data")
		}
		encryptedJson := datatypes.JSON(marshaledJson)

		// persist to DB. The notification payload carries the encrypted data,
		// which is not in the row, so it is built from the object with that
		// data put back. It is recorded in the same transaction as the row, so
		// a secret definition that exists always has its notification on
		// record, and a notification the server cannot carry rolls the create
		// back with a 413.
		if result := h.WriteNotify(c, func(db *gorm.DB) (*apiserver_lib.Notification, error) {
			// clear id so a retried create does not reuse a rolled-back key
			secretDefinition.ID = nil
			// restore Data; BeforeCreate nils it
			secretDefinition.Data = data
			if err := db.Create(&secretDefinition).Error; err != nil {
				return nil, err
			}
			secretDefinition.Data = &encryptedJson

			// notify controller if reconciliation is required
			if *secretDefinition.Reconciled {
				return nil, nil
			}
			return apiserver_lib.NewNotification(
				&secretDefinition,
				notifications.NotificationOperationCreated,
				notif.SecretDefinitionCreateSubject,
			)
		}); result.Error != nil {
			h.Logger.Error("handler error: error persisting secret definition to DB", zap.Error(result.Error))
			// check if this is a custom HTTP error with specific status code
			var httpErr *util_v0.HttpError
			if errors.As(result.Error, &httpErr) {
				return apiserver_lib.ResponseStatusErr(
					httpErr.GetStatusCode(), c, nil, result.Error, fullyQualifiedType,
				)
			}
			return apiserver_lib.RespondWriteError(
				c,
				h.Logger,
				result.Error,
				new(v0.SecretDefinition),
				fullyQualifiedType,
			)
		}

		response, err := apiserver_lib.CreateResponse(
			apiserver_lib.SingleObjectMeta(),
			secretDefinition,
			fullyQualifiedType,
		)
		if err != nil {
			h.Logger.Error("handler error: error creating response", zap.Error(err))
			return apiserver_lib.ResponseStatus500(c, nil, err, fullyQualifiedType)
		}

		return apiserver_lib.ResponseStatus201(c, *response)
	}
}
