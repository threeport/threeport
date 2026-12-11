package v0

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	gorm "gorm.io/gorm"

	lib "github.com/threeport/threeport/pkg/api/lib/v0"
	auth "github.com/threeport/threeport/pkg/auth/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// setupControlPlaneValidateDB gives the tier hooks a real GORM session.
//
// Every test here goes through one. The hooks read the call shape off the
// statement and the immutability check compares against the row as committed,
// so a hand-built *gorm.DB models neither - it passes while describing a
// situation that does not occur, which is how an earlier version of these
// tests gave false confidence about exactly the bug review found.
func setupControlPlaneValidateDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	// AttachedObjectReference comes along because the shared relationship
	// hooks read it on every write
	require.NoError(t, db.AutoMigrate(&ControlPlaneDefinition{}, &AttachedObjectReference{}))

	return db
}

// createControlPlaneDefinition inserts a definition at the given tier and
// returns it reloaded, which is what the PATCH handler passes to Updates.
func createControlPlaneDefinition(t *testing.T, db *gorm.DB, name, tier string) ControlPlaneDefinition {
	t.Helper()
	created := &ControlPlaneDefinition{
		Definition: Definition{Name: util.Ptr(name)},
		Tier:       util.Ptr(tier),
	}
	require.NoError(t, db.Create(created).Error)

	var loaded ControlPlaneDefinition
	require.NoError(t, db.First(&loaded, *created.ID).Error)

	return loaded
}

// TestValidateTierRejectsAnUnknownValue covers the API's own check on Tier.
//
// The CLI validates --tier, but that is one door into this field: anything
// reaching the API directly bypasses it. Tier gates production-only behavior -
// database topology, replica counts, backups - so an unrecognised value does
// not fail anywhere, it quietly takes the development branch in every one of
// them. A control plane would then read as configured while behaving as if it
// were not, which is worse than a rejected create.
func TestValidateTierRejectsAnUnknownValue(t *testing.T) {
	for _, tier := range ControlPlaneTiers {
		assert.NoError(t, validateTier(&tier), "%s is a tier", tier)
	}

	assert.NoError(t, validateTier(nil), "an unset tier takes the column default")

	for _, unknown := range []string{"", "Production", "prod", "banana"} {
		err := validateTier(&unknown)
		require.Error(t, err, "%q is not a tier", unknown)
		assert.Contains(t, err.Error(), "must be one of")
		var httpError *util.HttpError
		require.ErrorAs(t, err, &httpError)
		assert.Equal(
			t, http.StatusBadRequest, httpError.StatusCode,
			"a rejected value is the caller's error, not the server's",
		)
	}
}

// TestTierHooksRejectAnUnknownValue covers the wiring rather than the check.
//
// A validation function nothing calls passes its own test while the API still
// accepts anything, so the value is pushed through the database: both the
// create and the update path have to reject it, since a tier can be written
// on either.
func TestTierHooksRejectAnUnknownValue(t *testing.T) {
	t.Run("a create carrying an unknown tier is rejected", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)

		err := db.Create(&ControlPlaneDefinition{
			Definition: Definition{Name: util.Ptr("cpd-bad-create")},
			Tier:       util.Ptr("banana"),
		}).Error
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be one of")
	})

	t.Run("a create at a known tier is accepted", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)

		for _, tier := range ControlPlaneTiers {
			assert.NoError(t, db.Create(&ControlPlaneDefinition{
				Definition: Definition{Name: util.Ptr("cpd-" + tier)},
				Tier:       util.Ptr(tier),
			}).Error, "%s is a tier", tier)
		}
	})

	t.Run("a create with no tier takes the column default", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)

		assert.NoError(t, db.Create(&ControlPlaneDefinition{
			Definition: Definition{Name: util.Ptr("cpd-no-tier")},
		}).Error)
	})
}

// TestTierIsValidatedOnThePatchShape covers which object the update hook reads.
//
// A PATCH reaches GORM as Model(stored).Updates(incoming), so the hook's
// receiver is the row as stored and the values being written are a separate
// object. Checking the receiver asks whether the tier already recorded is
// valid, which is the wrong question: the bad value sails past because the
// stored one is good.
//
// Immutability rejects this request either way, so the message is what
// separates the two readings - reading the receiver reports a tier that
// cannot be changed, when the real complaint is that 'banana' is not a tier.
func TestTierIsValidatedOnThePatchShape(t *testing.T) {
	db := setupControlPlaneValidateDB(t)
	stored := createControlPlaneDefinition(t, db, "cpd-patch-invalid", ControlPlaneTierDevelopment)

	err := db.Model(&stored).Updates(&ControlPlaneDefinition{Tier: util.Ptr("banana")}).Error
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be one of", "the value being written is what is checked")
	assert.Contains(t, err.Error(), "banana")
}

// TestTierCannotBeChangedAfterCreation covers the tier's immutability.
//
// The tier is read at install time to decide replica counts, database
// topology and backups. Rewriting the field afterwards reconfigures none of
// that, so a definition whose tier had been changed would describe a control
// plane that was never built that way - and the field exists precisely to be
// trusted by the things that read it.
//
// Both call shapes are covered because they fail differently: under PATCH the
// incoming values are a separate object, under PUT they are the row itself.
func TestTierCannotBeChangedAfterCreation(t *testing.T) {
	t.Run("a patch that moves the tier is rejected", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)
		stored := createControlPlaneDefinition(t, db, "cpd-patch-change", ControlPlaneTierDevelopment)

		err := db.Model(&stored).Updates(&ControlPlaneDefinition{
			Tier: util.Ptr(ControlPlaneTierProduction),
		}).Error
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be changed after creation")
	})

	t.Run("a replace that moves the tier is rejected", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)
		stored := createControlPlaneDefinition(t, db, "cpd-put-change", ControlPlaneTierDevelopment)
		stored.Tier = util.Ptr(ControlPlaneTierProduction)

		err := db.Save(&stored).Error
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be changed after creation")
	})

	t.Run("a replace carrying the recorded tier is accepted", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)
		stored := createControlPlaneDefinition(t, db, "cpd-put-same", ControlPlaneTierProduction)
		stored.AuthEnabled = util.Ptr(true)

		assert.NoError(
			t, db.Save(&stored).Error,
			"the config layer replaces with the tier carried forward; that must keep working",
		)
	})

	t.Run("a patch restating the same tier is accepted", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)
		stored := createControlPlaneDefinition(t, db, "cpd-patch-same", ControlPlaneTierProduction)

		assert.NoError(t, db.Model(&stored).Updates(&ControlPlaneDefinition{
			Tier: util.Ptr(ControlPlaneTierProduction),
		}).Error, "writing the value it already holds changes nothing")
	})

	t.Run("the reconciler's flag write is left alone", func(t *testing.T) {
		db := setupControlPlaneValidateDB(t)
		stored := createControlPlaneDefinition(t, db, "cpd-reconciled", ControlPlaneTierProduction)

		// the shape control_plane_definition_reconciler_gen.go uses to mark
		// an object reconciled: an update that mentions no tier at all
		assert.NoError(t, db.Model(&stored).Updates(&ControlPlaneDefinition{
			Reconciliation: Reconciliation{Reconciled: util.Ptr(true)},
		}).Error, "a patch that does not write the tier is not changing it")
	})
}

// TestModuleInstallKeptDropsTheClearMarker keeps an empty value after a clear.
func TestModuleInstallKeptDropsTheClearMarker(t *testing.T) {
	request := "example.com/example-module-api@example/v1"
	clear := ModuleInstallClear(request)
	assert.Equal(t, "", ModuleInstallKept("", clear))
	assert.Equal(t, request, ModuleInstallKept(request, request))
}

// TestModuleInstallUpdateKeepsAPendingRequest rejects a second request that still sees an empty field.
// The first update commits, and the copy loaded before that update then conflicts.
func TestModuleInstallUpdateKeepsAPendingRequest(t *testing.T) {
	db := setupControlPlaneAuthDB(t)
	stored := storedControlPlaneInstance(t, db, "root", true)
	stale := stored

	// the first request is stored
	first := "example.com/example-module-api@example/v1"
	require.NoError(t, db.Model(&stored).Updates(&ControlPlaneInstance{ModuleInstall: &first}).Error)

	// a copy that still holds the empty field cannot replace it
	second := "example.com/example-module-api@example/v2"
	err := db.Model(&stale).Updates(&ControlPlaneInstance{ModuleInstall: &second}).Error
	require.Error(t, err)
	assert.ErrorContains(t, err, ErrModuleInstallPending.Error())
	var httpError *util.HttpError
	require.ErrorAs(t, err, &httpError)
	assert.Equal(t, http.StatusConflict, httpError.StatusCode)

	var row ControlPlaneInstance
	require.NoError(t, db.First(&row, *stored.ID).Error)
	assert.Equal(t, first, util.DerefString(row.ModuleInstall))

	// an empty value does not clear the stored request
	blank := ""
	err = db.Model(&stale).Updates(&ControlPlaneInstance{ModuleInstall: &blank}).Error
	require.Error(t, err)
	require.NoError(t, db.First(&row, *stored.ID).Error)
	assert.Equal(t, first, util.DerefString(row.ModuleInstall))

	// a clear names the request it finishes, and the next request is stored
	clear := ModuleInstallClear(first)
	require.NoError(t, db.Model(&stale).Updates(&ControlPlaneInstance{ModuleInstall: &clear}).Error)
	require.NoError(t, db.First(&row, *stored.ID).Error)
	assert.Empty(t, util.DerefString(row.ModuleInstall))
	require.NoError(t, db.Model(&stale).Updates(&ControlPlaneInstance{ModuleInstall: &second}).Error)
	require.NoError(t, db.First(&row, *stored.ID).Error)
	assert.Equal(t, second, util.DerefString(row.ModuleInstall))
}

// storedControlPlaneInstance inserts a row and returns it as the database holds it.
func storedControlPlaneInstance(t *testing.T, db *gorm.DB, name string, self bool) ControlPlaneInstance {
	t.Helper()

	// create the related rows the instance columns point at
	runtimeID := runtimeOn(t, db, KubernetesRuntimeInfraProviderKind, name+"-runtime")
	definitionID := controlPlaneDefinitionWithAuth(t, db, name+"-definition", true)
	created := ControlPlaneInstance{
		Instance:                    Instance{Name: util.Ptr(name)},
		Namespace:                   util.Ptr("threeport-" + name),
		ControlPlaneDefinitionID:    definitionID,
		KubernetesRuntimeInstanceID: runtimeID,
		IsSelf:                      util.Ptr(self),
	}
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(&created).Error)

	var loaded ControlPlaneInstance
	require.NoError(t, db.First(&loaded, *created.ID).Error)
	return loaded
}

// TestControlPlaneInstanceUpdateRefusesAForeignDesiredStateChange rejects a replace of a control plane this API does not serve.
// Reconciliation stays writable, and an empty column may be filled once.
func TestControlPlaneInstanceUpdateRefusesAForeignDesiredStateChange(t *testing.T) {
	// store a control plane this API does not serve
	db := setupControlPlaneAuthDB(t)
	stored := storedControlPlaneInstance(t, db, "child", false)

	refused := func(err error, field string) {
		t.Helper()
		require.Error(t, err)
		assert.Contains(t, err.Error(), field)
		var httpError *util.HttpError
		require.ErrorAs(t, err, &httpError)
		assert.Equal(t, http.StatusBadRequest, httpError.StatusCode)
	}

	t.Run("a controller list change is refused", func(t *testing.T) {
		apis := "agent"
		refused(db.Model(&stored).Updates(&ControlPlaneInstance{Apis: &apis}).Error, "Apis")
	})

	t.Run("another desired field is refused", func(t *testing.T) {
		namespace := "threeport-other"
		refused(db.Model(&stored).Updates(&ControlPlaneInstance{Namespace: &namespace}).Error, "Namespace")
	})

	t.Run("an empty image namespace cannot be filled", func(t *testing.T) {
		imageNamespace := "ghcr.io/threeport"
		refused(db.Model(&stored).Updates(&ControlPlaneInstance{
			ImageNamespace: &imageNamespace,
		}).Error, "ImageNamespace")
	})

	t.Run("the control plane this API serves can change its list", func(t *testing.T) {
		self := storedControlPlaneInstance(t, db, "self", true)
		apis := "agent"
		require.NoError(t, db.Model(&self).Updates(&ControlPlaneInstance{Apis: &apis}).Error)
	})

	t.Run("a reconciliation patch is allowed", func(t *testing.T) {
		reconciled := true
		acknowledged := time.Now().UTC()
		require.NoError(t, db.Model(&stored).Updates(&ControlPlaneInstance{
			Reconciliation: Reconciliation{
				Reconciled:           &reconciled,
				CreationAcknowledged: &acknowledged,
			},
		}).Error)

		// keep reconciliation writable after the column has a value
		reconciled = false
		require.NoError(t, db.Model(&stored).Updates(&ControlPlaneInstance{
			Reconciliation: Reconciliation{Reconciled: &reconciled},
		}).Error)
	})

	t.Run("the parent link written during create is allowed", func(t *testing.T) {
		parent := storedControlPlaneInstance(t, db, "parent", true)
		replacement := stored
		replacement.ParentControlPlaneInstanceID = parent.ID
		require.NoError(t, db.Model(&stored).Updates(&replacement).Error)
	})

	t.Run("create records the endpoint, the certs, and the parent link", func(t *testing.T) {
		fresh := storedControlPlaneInstance(t, db, "created-child", false)
		parent := storedControlPlaneInstance(t, db, "recorded-parent", true)
		replacement := fresh
		endpoint := "https://child.example"
		cert := "cert"
		replacement.ApiServerEndpoint = &endpoint
		replacement.CACert = &cert
		replacement.ClientCert = &cert
		replacement.ClientKey = &cert
		replacement.ParentControlPlaneInstanceID = parent.ID
		require.NoError(t, db.Model(&fresh).Updates(&replacement).Error)

		// the same certificates on a retry are unchanged
		require.NoError(t, db.Model(&fresh).Updates(&replacement).Error)

		// a column that already holds a value cannot be rewritten
		moved := "https://child-moved.example"
		replacement.ApiServerEndpoint = &moved
		refused(db.Model(&fresh).Updates(&replacement).Error, "ApiServerEndpoint")
	})

	t.Run("that create record cannot also change the controller list", func(t *testing.T) {
		fresh := storedControlPlaneInstance(t, db, "listed-child", false)
		parent := storedControlPlaneInstance(t, db, "listed-parent", true)
		replacement := fresh
		endpoint := "https://listed.example"
		apis := "agent"
		replacement.ApiServerEndpoint = &endpoint
		replacement.ParentControlPlaneInstanceID = parent.ID
		replacement.Apis = &apis
		refused(db.Model(&fresh).Updates(&replacement).Error, "Apis")
	})

	t.Run("a delete schedule is allowed", func(t *testing.T) {
		scheduled := time.Now().UTC()
		reconciled := false
		require.NoError(t, db.Model(&stored).Updates(&ControlPlaneInstance{
			Reconciliation: Reconciliation{
				DeletionScheduled: &scheduled,
				Reconciled:        &reconciled,
			},
		}).Error)
	})

	t.Run("a replace cannot claim the row serves this API", func(t *testing.T) {
		replacement := stored
		apis := "agent"
		self := true
		replacement.Apis = &apis
		replacement.IsSelf = &self
		refused(db.Save(&replacement).Error, "IsSelf")
	})

	t.Run("a managed row may change the image and the controller list", func(t *testing.T) {
		// link the row, then reload so the next update sees the stored parent
		managed := storedControlPlaneInstance(t, db, "managed", false)
		parent := storedControlPlaneInstance(t, db, "managed-parent", true)
		require.NoError(t, db.Model(&managed).Updates(&ControlPlaneInstance{
			ParentControlPlaneInstanceID: parent.ID,
		}).Error)
		require.NoError(t, db.First(&managed, *managed.ID).Error)

		apis := "agent"
		require.NoError(t, db.Model(&managed).Updates(&ControlPlaneInstance{Apis: &apis}).Error)
		tag := "v1.0.7"
		require.NoError(t, db.Model(&managed).Updates(&ControlPlaneInstance{ImageTag: &tag}).Error)
		namespace := "threeport"
		require.NoError(t, db.Model(&managed).Updates(&ControlPlaneInstance{ImageNamespace: &namespace}).Error)
		otherNamespace := "threeport-other"
		refused(db.Model(&managed).Updates(&ControlPlaneInstance{Namespace: &otherNamespace}).Error, "Namespace")
		endpoint := "https://child.example"
		require.NoError(t, db.Model(&managed).Updates(&ControlPlaneInstance{ApiServerEndpoint: &endpoint}).Error)
		otherEndpoint := "https://other.example"
		refused(db.Model(&managed).Updates(&ControlPlaneInstance{ApiServerEndpoint: &otherEndpoint}).Error, "ApiServerEndpoint")
	})

	t.Run("the parent manages the row this API serves", func(t *testing.T) {
		// the parent link is written while the row is still a root
		owned := storedControlPlaneInstance(t, db, "owned-self", true)
		parent := storedControlPlaneInstance(t, db, "owned-parent", true)
		require.NoError(t, db.Model(&owned).Updates(&ControlPlaneInstance{
			ParentControlPlaneInstanceID: parent.ID,
		}).Error)
		require.NoError(t, db.First(&owned, *owned.ID).Error)

		apis := "agent"
		err := db.Model(&owned).Updates(&ControlPlaneInstance{Apis: &apis}).Error
		refused(err, "Apis")
		assert.ErrorContains(t, err, ErrRequestMustBeMadeToParent.Error())

		owner := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
			CommonName: "threeport-owner",
		}))
		require.NoError(t, owner.Model(&owned).Updates(&ControlPlaneInstance{Apis: &apis}).Error)
		tag := "v1.0.7"
		require.NoError(t, owner.Model(&owned).Updates(&ControlPlaneInstance{ImageTag: &tag}).Error)

		authOff := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
			OrganizationalUnit: auth.OUControlPlane,
		}))
		namespace := "threeport"
		refused(authOff.Model(&owned).Updates(&ControlPlaneInstance{ImageNamespace: &namespace}).Error, "ImageNamespace")

		alice := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
			CommonName: "alice",
		}))
		other := "rest-api"
		refused(alice.Model(&owned).Updates(&ControlPlaneInstance{Apis: &other}).Error, "Apis")

		// the owner retargets the restored name and namespace
		otherNamespace := "threeport-other"
		require.NoError(t, owner.Model(&owned).Updates(&ControlPlaneInstance{Namespace: &otherNamespace}).Error)
		renamed := "owned-self-renamed"
		require.NoError(t, owner.Model(&owned).Updates(&ControlPlaneInstance{Name: &renamed}).Error)
		aliceNamespace := "threeport-alice"
		refused(alice.Model(&owned).Updates(&ControlPlaneInstance{Namespace: &aliceNamespace}).Error, "Namespace")

		scheduled := time.Now().UTC()
		reconciled := false
		require.NoError(t, db.Model(&owned).Updates(&ControlPlaneInstance{
			Reconciliation: Reconciliation{
				DeletionScheduled: &scheduled,
				Reconciled:        &reconciled,
			},
		}).Error)
	})

	t.Run("the owner refreshes a copied genesis row", func(t *testing.T) {
		// store a copy that already has an image and a certificate
		copied := storedControlPlaneInstance(t, db, "copied-genesis", false)
		oldTag := "old"
		oldCert := "old-cert"
		require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Model(&copied).Updates(&ControlPlaneInstance{
			ImageTag: &oldTag,
			CACert:   &oldCert,
		}).Error)
		require.NoError(t, db.First(&copied, *copied.ID).Error)

		// the owner writes the serving name, image, and certificate
		owner := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
			CommonName: "threeport-owner",
		}))
		name := "genesis-current"
		tag := "current"
		cert := "current-cert"
		require.NoError(t, owner.Model(&copied).Updates(&ControlPlaneInstance{
			Name:     &name,
			ImageTag: &tag,
			CACert:   &cert,
		}).Error)

		// the stored row keeps the serving name, image, and certificate
		require.NoError(t, db.First(&copied, *copied.ID).Error)
		require.NotNil(t, copied.Name)
		require.Equal(t, name, *copied.Name)
		require.NotNil(t, copied.ImageTag)
		require.Equal(t, tag, *copied.ImageTag)
		require.NotNil(t, copied.CACert)
		require.Equal(t, cert, *copied.CACert)

		// another caller cannot rewrite the image
		alice := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
			CommonName: "alice",
		}))
		other := "alice"
		refused(alice.Model(&copied).Updates(&ControlPlaneInstance{ImageTag: &other}).Error, "ImageTag")
	})
}

// TestChildControlPlaneRequest rejects a command aimed at the control plane a parent manages.
func TestChildControlPlaneRequest(t *testing.T) {
	parent := uint(9)
	self := true
	other := false

	// allow a root and the child row a parent stores
	require.NoError(t, ChildControlPlaneRequest(nil))
	require.NoError(t, ChildControlPlaneRequest(&ControlPlaneInstance{IsSelf: &self}))
	require.NoError(t, ChildControlPlaneRequest(&ControlPlaneInstance{
		ParentControlPlaneInstanceID: &parent,
		IsSelf:                       &other,
	}))

	// reject the child itself
	err := ChildControlPlaneRequest(&ControlPlaneInstance{
		ParentControlPlaneInstanceID: &parent,
		IsSelf:                       &self,
	})
	require.EqualError(t, err, "request must be made to parent")
}

// TestBeforeDeleteRejectsChildSelf checks a stored row before it is deleted.
func TestBeforeDeleteRejectsChildSelf(t *testing.T) {
	db := setupControlPlaneAuthDB(t)
	runtime := runtimeOn(t, db, KubernetesRuntimeInfraProviderKind, "delete-runtime")
	definition := controlPlaneDefinitionWithAuth(t, db, "delete-definition", true)

	// insert the root, the child deleting itself, and the parent-operated row
	root := controlPlaneRow(t, db, "delete-root", definition, runtime, nil, util.Ptr(true))
	childSelf := controlPlaneRow(t, db, "delete-child-self", definition, runtime, root.ID, util.Ptr(true))
	parentRow := controlPlaneRow(t, db, "delete-parent-row", definition, runtime, root.ID, util.Ptr(false))

	require.ErrorIs(t, callBeforeDelete(db, childSelf), ErrRequestMustBeMadeToParent)
	require.NoError(t, callBeforeDelete(db, parentRow))

	// the root is refused while the child rows name it as their parent
	err := callBeforeDelete(db, root)
	var refused *DeleteRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, err.Error(), "delete-child-self")
	assert.Contains(t, err.Error(), "delete-parent-row")
}

// TestControlPlaneFleetMatrix covers root, child, parent record, and grandchild.
func TestControlPlaneFleetMatrix(t *testing.T) {
	db := setupControlPlaneAuthDB(t)
	runtime := runtimeOn(t, db, KubernetesRuntimeInfraProviderKind, "fleet-runtime")
	definition := controlPlaneDefinitionWithAuth(t, db, "fleet-definition", true)

	// build the chain root, child, grandchild, and a parent row that itself has a parent
	root := controlPlaneRow(t, db, "fleet-root", definition, runtime, nil, util.Ptr(true))
	child := controlPlaneRow(t, db, "fleet-child", definition, runtime, root.ID, util.Ptr(true))
	grandchild := controlPlaneRow(t, db, "fleet-grandchild", definition, runtime, child.ID, util.Ptr(true))
	parentOfChild := controlPlaneRow(t, db, "fleet-parent-row", definition, runtime, root.ID, util.Ptr(false))

	// a request about the child or grandchild itself is refused
	require.NoError(t, ChildControlPlaneRequest(root))
	require.ErrorIs(t, ChildControlPlaneRequest(child), ErrRequestMustBeMadeToParent)
	require.ErrorIs(t, ChildControlPlaneRequest(grandchild), ErrRequestMustBeMadeToParent)
	require.NoError(t, ChildControlPlaneRequest(parentOfChild))

	// delete follows the same shapes, including a parent row that has its own parent
	var refused *DeleteRefusedError
	require.ErrorAs(t, callBeforeDelete(db, root), &refused, "the root is a parent")
	require.ErrorIs(t, callBeforeDelete(db, child), ErrRequestMustBeMadeToParent)
	require.ErrorIs(t, callBeforeDelete(db, grandchild), ErrRequestMustBeMadeToParent)
	require.NoError(t, callBeforeDelete(db, parentOfChild))

	// a name change on the grandchild is a request to the parent
	renamed := "fleet-grandchild-renamed"
	err := db.Model(grandchild).Updates(&ControlPlaneInstance{Instance: Instance{Name: &renamed}}).Error
	require.ErrorContains(t, err, ErrRequestMustBeMadeToParent.Error())

	// a name change on a stored parent row is not a request this API serves
	parentName := "fleet-parent-renamed"
	err = db.Model(parentOfChild).Updates(&ControlPlaneInstance{Instance: Instance{Name: &parentName}}).Error
	require.ErrorContains(t, err, "does not serve")

	// the parent caller changes the child and the grandchild this API serves
	parentCaller := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
		CommonName: "threeport-owner",
	}))
	apis := "agent"
	require.NoError(t, parentCaller.Model(child).Updates(&ControlPlaneInstance{Apis: &apis}).Error)
	childName := "fleet-child-from-parent"
	require.NoError(t, parentCaller.Model(child).Updates(&ControlPlaneInstance{Instance: Instance{Name: &childName}}).Error)
	require.NoError(t, parentCaller.Model(grandchild).Updates(&ControlPlaneInstance{Apis: &apis}).Error)
	grandchildName := "fleet-grandchild-from-parent"
	require.NoError(t, parentCaller.Model(grandchild).Updates(&ControlPlaneInstance{Instance: Instance{Name: &grandchildName}}).Error)

	// the parent caller retargets the child row this API stores
	require.NoError(t, parentCaller.Model(parentOfChild).Updates(&ControlPlaneInstance{Instance: Instance{Name: &parentName}}).Error)

	// a controller certificate carries the API namespace and still clears the request
	from := "primary-06"
	require.NoError(t, parentCaller.Model(child).Updates(&ControlPlaneInstance{FromNamespace: &from}).Error)
	controller := db.WithContext(lib.WithCaller(context.Background(), lib.CallerIdentity{
		CommonName:         "control-plane-controller",
		OrganizationalUnit: auth.OUControlPlane,
		Organization:       "threeport-api",
	}))
	cleared := ""
	require.NoError(t, controller.Model(child).Updates(&ControlPlaneInstance{FromNamespace: &cleared}).Error)
}

// controlPlaneRow inserts a control plane with the parent and self flags under test.
func controlPlaneRow(
	t *testing.T,
	db *gorm.DB,
	name string,
	definitionID *uint,
	runtimeID *uint,
	parentID *uint,
	isSelf *bool,
) *ControlPlaneInstance {
	t.Helper()
	row := &ControlPlaneInstance{
		Instance:                     Instance{Name: util.Ptr(name)},
		Namespace:                    util.Ptr("threeport-control-plane"),
		ControlPlaneDefinitionID:     definitionID,
		KubernetesRuntimeInstanceID:  runtimeID,
		ParentControlPlaneInstanceID: parentID,
		IsSelf:                       isSelf,
	}
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(row).Error)
	return row
}

// callBeforeDelete loads the stored row and runs the delete check.
func callBeforeDelete(db *gorm.DB, row *ControlPlaneInstance) error {
	// load the stored row rather than the values on the caller; the context
	// gives the session its own statement, so setting Model and Dest below
	// leaves db's statement as it was
	tx := db.Session(&gorm.Session{NewDB: true, Context: context.Background()})
	tx.Statement.Model = row
	tx.Statement.Dest = row
	return row.beforeDelete(tx)
}
