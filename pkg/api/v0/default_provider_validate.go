package v0

import (
	"fmt"

	"gorm.io/gorm"

	lib "github.com/threeport/threeport/pkg/api/lib/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// rejectSecondDefaultProvider returns a 400 error when a provider of the
// model's type other than the row with the given id already has
// DefaultProvider true. Pass a nil id on create, where the new row has no
// id yet. model is a pointer to an empty value of the provider type, which
// scopes the count to that type's table and leaves out soft-deleted rows.
func rejectSecondDefaultProvider(tx *gorm.DB, model interface{}, id *uint, kind string) error {
	query := lib.NewCleanSession(tx).Model(model).Where("default_provider = ?", true)
	if id != nil {
		query = query.Where("id <> ?", *id)
	}

	var count int64
	if err := query.Count(&count).Error; err != nil {
		return fmt.Errorf("failed to count default %s providers: %w", kind, err)
	}
	if count > 0 {
		return util.NewBadRequestError(fmt.Sprintf(
			"another %s provider is already the default - set default provider to false on it first",
			kind,
		))
	}

	return nil
}

// isSettingDefaultProvider reports whether the current update writes
// DefaultProvider true onto a row that did not have it true. An update
// that leaves the field as it was, including a replace of the current
// default that keeps it true, reports false, so rows stored before this
// check, which may hold two defaults, stay writable. Works under both the
// PATCH and PUT call shapes; see pkg/api/lib/v0/update_helpers.go.
func isSettingDefaultProvider(tx *gorm.DB) (bool, error) {
	// read the inbound value first: an update that does not write true
	// needs no DB read to compare against the stored row
	incoming, err := incomingDefaultProvider(lib.IncomingValues(tx))
	if err != nil || incoming == nil || !*incoming {
		return false, err
	}
	return lib.IsFieldChanged(tx, "DefaultProvider")
}

// incomingDefaultProvider returns the DefaultProvider value an update
// writes. dest is the update's inbound values: a provider struct pointer
// from the API handlers, or a map for a map-shaped update.
func incomingDefaultProvider(dest interface{}) (*bool, error) {
	switch d := dest.(type) {
	case *GcpProvider:
		return d.DefaultProvider, nil
	case *OciProvider:
		return d.DefaultProvider, nil
	case *AwsProvider:
		return d.DefaultProvider, nil
	case map[string]interface{}:
		for _, key := range []string{"DefaultProvider", "default_provider"} {
			if value, found := d[key]; found {
				switch v := value.(type) {
				case bool:
					return &v, nil
				case *bool:
					return v, nil
				}
				return nil, fmt.Errorf("cannot validate default provider: %s is %T, not bool", key, value)
			}
		}
		return nil, nil
	}
	return nil, fmt.Errorf("cannot validate default provider: update carries %T", dest)
}
