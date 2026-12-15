package v0

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/threeport/threeport/pkg/encryption/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// defaultProviderCase builds rows of one provider type for the
// single-default tests, so each test runs against GCP, OCI, and AWS.
type defaultProviderCase struct {
	kind string
	// model is an empty value of the type, for migration and loading
	model func() interface{}
	// build returns a new provider with the given name and DefaultProvider
	build func(name string, defaultProvider *bool) interface{}
	// patch returns a sparse update setting only DefaultProvider
	patch func(defaultProvider *bool) interface{}
	// patchRegion returns a sparse update setting only DefaultRegion
	patchRegion func(region string) interface{}
	// setDefault sets DefaultProvider on a loaded row, for a replace
	setDefault func(obj interface{}, defaultProvider *bool)
	// fields returns the id and DefaultProvider of a row
	fields func(obj interface{}) (*uint, *bool)
}

var defaultProviderCases = []defaultProviderCase{
	{
		kind:  "GCP",
		model: func() interface{} { return &GcpProvider{} },
		build: func(name string, defaultProvider *bool) interface{} {
			return &GcpProvider{
				Name:            util.Ptr(name),
				ProjectID:       util.Ptr("test-project"),
				DefaultRegion:   util.Ptr("us-central1"),
				DefaultProvider: defaultProvider,
			}
		},
		patch: func(defaultProvider *bool) interface{} {
			return &GcpProvider{DefaultProvider: defaultProvider}
		},
		patchRegion: func(region string) interface{} {
			return &GcpProvider{DefaultRegion: util.Ptr(region)}
		},
		setDefault: func(obj interface{}, defaultProvider *bool) {
			obj.(*GcpProvider).DefaultProvider = defaultProvider
		},
		fields: func(obj interface{}) (*uint, *bool) {
			p := obj.(*GcpProvider)
			return p.ID, p.DefaultProvider
		},
	},
	{
		kind:  "OCI",
		model: func() interface{} { return &OciProvider{} },
		build: func(name string, defaultProvider *bool) interface{} {
			return &OciProvider{
				Name:            util.Ptr(name),
				UserOCID:        util.Ptr("ocid1.user.oc1..test"),
				TenancyOCID:     util.Ptr("ocid1.tenancy.oc1..test"),
				CompartmentOCID: util.Ptr("ocid1.compartment.oc1..test"),
				DefaultRegion:   util.Ptr("us-ashburn-1"),
				KeyFingerprint:  util.Ptr("aa:bb:cc"),
				PrivateKey:      util.Ptr("test-private-key"),
				DefaultProvider: defaultProvider,
			}
		},
		patch: func(defaultProvider *bool) interface{} {
			return &OciProvider{DefaultProvider: defaultProvider}
		},
		patchRegion: func(region string) interface{} {
			return &OciProvider{DefaultRegion: util.Ptr(region)}
		},
		setDefault: func(obj interface{}, defaultProvider *bool) {
			obj.(*OciProvider).DefaultProvider = defaultProvider
		},
		fields: func(obj interface{}) (*uint, *bool) {
			p := obj.(*OciProvider)
			return p.ID, p.DefaultProvider
		},
	},
	{
		kind:  "AWS",
		model: func() interface{} { return &AwsProvider{} },
		build: func(name string, defaultProvider *bool) interface{} {
			return &AwsProvider{
				Name:            util.Ptr(name),
				AccountID:       util.Ptr("555555555555"),
				DefaultRegion:   util.Ptr("us-east-1"),
				DefaultProvider: defaultProvider,
			}
		},
		patch: func(defaultProvider *bool) interface{} {
			return &AwsProvider{DefaultProvider: defaultProvider}
		},
		patchRegion: func(region string) interface{} {
			return &AwsProvider{DefaultRegion: util.Ptr(region)}
		},
		setDefault: func(obj interface{}, defaultProvider *bool) {
			obj.(*AwsProvider).DefaultProvider = defaultProvider
		},
		fields: func(obj interface{}) (*uint, *bool) {
			p := obj.(*AwsProvider)
			return p.ID, p.DefaultProvider
		},
	},
}

// setupDefaultProviderDB returns an in-memory sqlite DB with the provider
// tables migrated, plus the AttachedObjectReference table the relationship
// hooks read on update. Plants an encryption key because each provider type
// carries an encrypt-tagged field.
func setupDefaultProviderDB(t *testing.T, c defaultProviderCase) *gorm.DB {
	t.Helper()
	key, err := encryption.GenerateKey()
	require.NoError(t, err)
	t.Setenv(encryption.KeyEnvVar, key)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(c.model(), &AttachedObjectReference{}))
	return db
}

// createProvider inserts a provider and returns it re-read from the
// database, as the update handlers load it.
func createProvider(t *testing.T, db *gorm.DB, c defaultProviderCase, name string, defaultProvider *bool) interface{} {
	t.Helper()
	created := c.build(name, defaultProvider)
	require.NoError(t, db.Create(created).Error)
	id, _ := c.fields(created)
	return loadProvider(t, db, c, id)
}

// loadProvider reads the provider with the given id.
func loadProvider(t *testing.T, db *gorm.DB, c defaultProviderCase, id *uint) interface{} {
	t.Helper()
	loaded := c.model()
	require.NoError(t, db.First(loaded, *id).Error)
	return loaded
}

// requireBadRequest asserts err is the 400 the API handlers return.
func requireBadRequest(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var httpErr *util.HttpError
	require.True(t, errors.As(err, &httpErr), "error must be an HttpError, got %T: %v", err, err)
	assert.Equal(t, http.StatusBadRequest, httpErr.GetStatusCode())
	assert.ErrorContains(t, err, "is already the default")
}

// TestDefaultProviderCreateRejectsSecondDefault covers a create of a
// second default.
func TestDefaultProviderCreateRejectsSecondDefault(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			createProvider(t, db, c, "first", util.Ptr(true))

			requireBadRequest(t, db.Create(c.build("second", util.Ptr(true))).Error)
		})
	}
}

// TestDefaultProviderCreateAcceptsFirstDefault confirms the first default
// is accepted, and that a soft-deleted default does not count.
func TestDefaultProviderCreateAcceptsFirstDefault(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			deleted := createProvider(t, db, c, "deleted", util.Ptr(true))
			// skip the delete hooks, which read runtime instance tables
			// this test does not migrate
			require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Delete(deleted).Error)

			assert.NoError(t, db.Create(c.build("first", util.Ptr(true))).Error)
		})
	}
}

// TestDefaultProviderCreateAcceptsNonDefault covers a create that leaves
// DefaultProvider false, or unset, while a default exists.
func TestDefaultProviderCreateAcceptsNonDefault(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			createProvider(t, db, c, "first", util.Ptr(true))

			assert.NoError(t, db.Create(c.build("second", util.Ptr(false))).Error)
			assert.NoError(t, db.Create(c.build("third", nil)).Error)
		})
	}
}

// TestDefaultProviderUpdateRejectsSecondDefault covers a patch, a replace,
// and a map-shaped update that each make a second provider the default.
func TestDefaultProviderUpdateRejectsSecondDefault(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			createProvider(t, db, c, "first", util.Ptr(true))
			second := createProvider(t, db, c, "second", util.Ptr(false))
			secondID, _ := c.fields(second)

			// patch
			requireBadRequest(t, db.Model(second).Updates(c.patch(util.Ptr(true))).Error)

			// replace
			replaced := loadProvider(t, db, c, secondID)
			c.setDefault(replaced, util.Ptr(true))
			requireBadRequest(t, db.Save(replaced).Error)

			// map-shaped update
			requireBadRequest(t, db.Model(loadProvider(t, db, c, secondID)).Update("default_provider", true).Error)

			_, stored := c.fields(loadProvider(t, db, c, secondID))
			require.NotNil(t, stored)
			assert.False(t, *stored, "the rejected writes must not persist")
		})
	}
}

// TestDefaultProviderReplaceKeepsCurrentDefault covers a replace and a
// patch of the provider that is already the default, leaving it true.
func TestDefaultProviderReplaceKeepsCurrentDefault(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			first := createProvider(t, db, c, "first", util.Ptr(true))
			firstID, _ := c.fields(first)
			createProvider(t, db, c, "second", util.Ptr(false))

			replaced := loadProvider(t, db, c, firstID)
			c.setDefault(replaced, util.Ptr(true))
			assert.NoError(t, db.Save(replaced).Error)

			assert.NoError(t, db.Model(loadProvider(t, db, c, firstID)).Updates(c.patch(util.Ptr(true))).Error)
		})
	}
}

// TestDefaultProviderUpdateAcceptsUnrelatedField covers a patch of a
// non-default provider that does not touch DefaultProvider.
func TestDefaultProviderUpdateAcceptsUnrelatedField(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			createProvider(t, db, c, "first", util.Ptr(true))
			second := createProvider(t, db, c, "second", util.Ptr(false))

			assert.NoError(t, db.Model(second).Updates(c.patchRegion("other-region")).Error)
		})
	}
}

// TestDefaultProviderMoveDefaultInTwoWrites covers the documented way to
// change the default: clear the current one, then set the new one.
func TestDefaultProviderMoveDefaultInTwoWrites(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			first := createProvider(t, db, c, "first", util.Ptr(true))
			second := createProvider(t, db, c, "second", util.Ptr(false))

			require.NoError(t, db.Model(first).Updates(c.patch(util.Ptr(false))).Error)
			assert.NoError(t, db.Model(second).Updates(c.patch(util.Ptr(true))).Error)
		})
	}
}

// TestDefaultProviderExistingDuplicatesStayWritable covers rows stored
// before the check with two defaults: a replace that keeps one of them
// the default still succeeds.
func TestDefaultProviderExistingDuplicatesStayWritable(t *testing.T) {
	for _, c := range defaultProviderCases {
		t.Run(c.kind, func(t *testing.T) {
			db := setupDefaultProviderDB(t, c)
			first := createProvider(t, db, c, "first", util.Ptr(true))
			firstID, _ := c.fields(first)

			// store a second default past the hooks, as an older release could
			second := c.build("second", util.Ptr(true))
			require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(second).Error)

			replaced := loadProvider(t, db, c, firstID)
			assert.NoError(t, db.Save(replaced).Error)
		})
	}
}
