package v0

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// RefuseCreateDuringUninstall returns a 409 error when the module that
// registered as moduleApiName is being uninstalled, or has been. A module's
// create handlers call it in the transaction that inserts the object, before
// the insert.
//
// The core API refuses these creates too, but it checks before it proxies the
// request, and a request may take any time to arrive after that. The uninstall
// drops the module's tables once it finds no objects, so a create that commits
// after it looked would be lost.
//
// Reading the flag in the inserting transaction closes that gap. CockroachDB
// runs the transaction at serializable isolation, so it can only commit as if
// the flag was still unset when it did. It either commits before the uninstall
// lists the module's objects, which then finds the object, or it is aborted
// with SQLSTATE 40001, and RetryWrite runs it again and it is refused here.
func RefuseCreateDuringUninstall(tx *gorm.DB, moduleApiName string) error {
	// a new session, so the request's query scopes don't apply. Every column is
	// read, so a control plane that has no uninstall_started yet still works
	var moduleApi v0.ModuleApi
	err := tx.Session(&gorm.Session{NewDB: true}).
		Where("name = ?", moduleApiName).
		First(&moduleApi).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return util.NewConflictError(fmt.Sprintf(
			"module %s is not registered, so no objects can be created on it", moduleApiName,
		))
	case err != nil:
		return fmt.Errorf("failed to check whether module %s is being uninstalled: %w", moduleApiName, err)
	case moduleApi.UninstallStarted != nil && *moduleApi.UninstallStarted:
		return util.NewConflictError(fmt.Sprintf(
			"module %s is being uninstalled, so no objects can be created on it", moduleApiName,
		))
	}

	return nil
}
