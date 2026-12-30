package provider

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/iam/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestThreeportServiceAccountRoles_AssertsInstanceAdminRole asserts
// threeportServiceAccountRoles includes roles/compute.instanceAdmin.v1.
func TestThreeportServiceAccountRoles_AssertsInstanceAdminRole(t *testing.T) {
	assert.Contains(t, threeportServiceAccountRoles, "roles/compute.instanceAdmin.v1")
	assert.Contains(t, threeportServiceAccountRoles, "roles/compute.securityAdmin")
}

// TestGcpResourceLabels_SanitizesOwnerName covers lowercase, dashes, and the 63-char cap.
func TestGcpResourceLabels_SanitizesOwnerName(t *testing.T) {
	got := GcpResourceLabels("My_Provider.Name")
	assert.Equal(t, GcpLabelProvisionedByValue, got[GcpLabelProvisionedBy])
	assert.Equal(t, "my_provider-name", got[GcpLabelThreeportName])

	got = GcpResourceLabels("!!!")
	assert.Equal(t, "unnamed", got[GcpLabelThreeportName])
}

// TestProviderServiceAccountOwnedBy_RequiresOwnershipDescription covers reuse vs refuse.
func TestProviderServiceAccountOwnedBy_RequiresOwnershipDescription(t *testing.T) {
	name := "my-provider"
	owned := &iam.ServiceAccount{
		Description: "Service account for Threeport GcpProvider my-provider to manage GCP resources; " + GcpOwnershipDescription(name),
	}
	require.True(t, providerServiceAccountOwnedBy(owned, name))
	require.False(t, providerServiceAccountOwnedBy(owned, "other-provider"))
	require.False(t, providerServiceAccountOwnedBy(&iam.ServiceAccount{Description: "someone else"}, name))
	require.False(t, providerServiceAccountOwnedBy(nil, name))
}

// TestProviderServiceAccountOwnedBy_RejectsNamePrefix covers a shorter owner
// name that is a prefix of the stored name.
func TestProviderServiceAccountOwnedBy_RejectsNamePrefix(t *testing.T) {
	owned := &iam.ServiceAccount{
		Description: "Service account for Threeport GcpProvider app-prod to manage GCP resources; " + GcpOwnershipDescription("app-prod"),
	}

	require.True(t, providerServiceAccountOwnedBy(owned, "app-prod"))
	require.False(t, providerServiceAccountOwnedBy(owned, "app"))
}

// TestFormatServiceAccountID_IsAValidID covers the ID GCP accepts
// for names of every length and character set.
func TestFormatServiceAccountID_IsAValidID(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

	for _, name := range []string{
		"a", "dev-provider", "threeport-genesis-02", "My_Provider.Name", "!!!",
		"---", "ünïcödé-name", strings.Repeat("x", 500),
	} {
		id := formatServiceAccountID(name)
		require.LessOrEqual(t, len(id), 30, name)
		require.Regexp(t, valid, id, name)
		require.NotContains(t, id, "--", name)
	}
}

// TestFormatServiceAccountID_ExactIDs pins the ID derived for fixed names.
//
// Delete finds an account by deriving its ID again, so the exact output is a
// contract with every account already created: a change to the hash input, the
// hash length or the separator would leave those accounts unfound and orphaned
// while every comparison of the function with itself still passed. The hashes
// were computed apart from this code, as the first six hex characters of the
// sha256 of the name as given. Change these only by also migrating existing
// accounts.
func TestFormatServiceAccountID_ExactIDs(t *testing.T) {
	for name, want := range map[string]string{
		"dev-provider":         "threeport-svc-dev-provi-6b4a23",
		"threeport-genesis-01": "threeport-svc-threeport-6c166c",
		"threeport-genesis-02": "threeport-svc-threeport-813137",
		"my-provider":          "threeport-svc-my-provid-3c1d9c",
		"My-Provider":          "threeport-svc-my-provid-7f55f6",
		"a-very-long-threeport-provider-name-one": "threeport-svc-a-very-lo-549201",
		"!!!": "threeport-svc-svc-e84c53",
	} {
		require.Equal(t, want, formatServiceAccountID(name), name)
	}
}

// TestFormatServiceAccountID_KeepsReadableFragment covers the name still being
// visible in the ID.
func TestFormatServiceAccountID_KeepsReadableFragment(t *testing.T) {
	require.True(t, strings.HasPrefix(formatServiceAccountID("dev-provider"), "threeport-svc-dev-provi-"))
	require.True(t, strings.HasPrefix(formatServiceAccountID("a-b"), "threeport-svc-a-b-"))
	require.True(t, strings.HasPrefix(formatServiceAccountID("!!!"), "threeport-svc-svc-"))
	require.Len(t, formatServiceAccountID(strings.Repeat("x", 500)), 30)
}

// TestFormatServiceAccountID_DeterministicAndDistinct covers the property
// create and delete rely on: the same name always derives the same ID, and
// names a truncation or case-fold would merge do not.
func TestFormatServiceAccountID_DeterministicAndDistinct(t *testing.T) {
	require.Equal(t, formatServiceAccountID("my-provider"), formatServiceAccountID("my-provider"))

	names := []string{
		"threeport-genesis-01", "threeport-genesis-02", // share more than nine characters
		"my-provider", "My-Provider", "my_provider", // differ only by case or character
		"a-very-long-threeport-provider-name-one", "a-very-long-threeport-provider-name-two",
	}
	seen := map[string]string{}
	for _, name := range names {
		id := formatServiceAccountID(name)
		other, dup := seen[id]
		require.False(t, dup, "%q and %q derive %s", name, other, id)
		seen[id] = name
	}
}

// TestGkeServiceAccountDescription_EmbedsOwnership covers the GKE create path
// writing GcpOwnershipDescription so a later reuse can prove ownership.
func TestGkeServiceAccountDescription_EmbedsOwnership(t *testing.T) {
	name := "my-runtime"

	got := gkeServiceAccountDescription(name)

	require.Contains(t, got, GcpOwnershipDescription(name))
	require.True(t, createdForRuntime(&iam.ServiceAccount{Description: got}, name))
	require.False(t, createdForRuntime(&iam.ServiceAccount{Description: got}, "other-runtime"))
}

// TestGkeServiceAccountDescription_OldFormatIsUnowned covers a leftover GKE
// account created before the ownership suffix; reuse must fail closed.
func TestGkeServiceAccountDescription_OldFormatIsUnowned(t *testing.T) {
	name := "my-runtime"
	old := &iam.ServiceAccount{
		Email:       "threeport-svc-my-runtime@proj.iam.gserviceaccount.com",
		Description: fmt.Sprintf("Service account for Threeport instance %s to manage GCP resources", name),
	}

	require.False(t, createdForRuntime(old, name))
	require.Error(t, refuseUnownedExistingGCPServiceAccount(old, true, name, createdForRuntime))
}

// TestRefuseUnownedExistingGCPServiceAccount_AllowsOwnedReuse covers create vs reuse.
func TestRefuseUnownedExistingGCPServiceAccount_AllowsOwnedReuse(t *testing.T) {
	name := "my-runtime"
	owned := &iam.ServiceAccount{
		Email:       "threeport-svc-my-runtime@proj.iam.gserviceaccount.com",
		Description: gkeServiceAccountDescription(name),
	}

	require.NoError(t, refuseUnownedExistingGCPServiceAccount(owned, false, name, createdForRuntime))
	require.NoError(t, refuseUnownedExistingGCPServiceAccount(owned, true, name, createdForRuntime))
	require.Error(t, refuseUnownedExistingGCPServiceAccount(owned, true, "other-runtime", createdForRuntime))
}

// TestRefuseUnownedExistingGCPServiceAccount_RefusesCollidingNames covers two
// names that derive one service-account ID.
//
// The hash in the ID is six hex characters, so a pair that collides can be found
// on purpose. These two differ only in case, which the ownership marker in the
// description erases, so a check on the marker alone takes the first name's
// account for the second's and a key is created for it. The whole description
// keeps the names apart, as it does on delete.
func TestRefuseUnownedExistingGCPServiceAccount_RefusesCollidingNames(t *testing.T) {
	first := "aBCDefGHiJklmnopqrstuvwx"
	second := "ABcdEfGHijKLMnopqrstuvwx"
	require.Equal(
		t, formatServiceAccountID(first), formatServiceAccountID(second),
		"this test is meaningless unless the two names derive the same account id",
	)
	require.Equal(
		t, GcpOwnershipDescription(first), GcpOwnershipDescription(second),
		"this test is meaningless unless the ownership marker cannot tell them apart",
	)

	providerAccount := &iam.ServiceAccount{Description: gcpProviderServiceAccountDescription(first)}
	require.NoError(t, refuseUnownedExistingGCPServiceAccount(providerAccount, true, first, providerServiceAccountOwnedBy))
	require.Error(t, refuseUnownedExistingGCPServiceAccount(providerAccount, true, second, providerServiceAccountOwnedBy))

	runtimeAccount := &iam.ServiceAccount{Description: gkeServiceAccountDescription(first)}
	require.NoError(t, refuseUnownedExistingGCPServiceAccount(runtimeAccount, true, first, createdForRuntime))
	require.Error(t, refuseUnownedExistingGCPServiceAccount(runtimeAccount, true, second, createdForRuntime))
}

// TestRefuseUnownedExistingGCPServiceAccount_RefusesTheOtherKind covers a
// provider and a runtime of one name, which derive one ID and share a marker.
func TestRefuseUnownedExistingGCPServiceAccount_RefusesTheOtherKind(t *testing.T) {
	name := "dev"

	providerAccount := &iam.ServiceAccount{Description: gcpProviderServiceAccountDescription(name)}
	require.Error(t, refuseUnownedExistingGCPServiceAccount(providerAccount, true, name, createdForRuntime))

	runtimeAccount := &iam.ServiceAccount{Description: gkeServiceAccountDescription(name)}
	require.Error(t, refuseUnownedExistingGCPServiceAccount(runtimeAccount, true, name, providerServiceAccountOwnedBy))
}

// The delete path finds its service account by deriving the name from the
// provider's, which is not proof that Threeport created it. These cover what it
// does before stripping a project's IAM bindings and deleting the account.

// ownedServiceAccount returns a service account carrying Threeport's ownership
// marker for a provider, as the create path writes it.
func ownedServiceAccount(ownerName string) *iam.ServiceAccount {
	return &iam.ServiceAccount{
		Email: fmt.Sprintf("%s@a-project.iam.gserviceaccount.com", generateServiceAccountID(ownerName)),
		Description: fmt.Sprintf(
			"Service account for Threeport GcpProvider %s to manage GCP resources; %s",
			ownerName,
			GcpOwnershipDescription(ownerName),
		),
	}
}

func TestGcpServiceAccountDeletable_OwnedAccount(t *testing.T) {
	deletable, err := gcpServiceAccountDeletable(
		ownedServiceAccount("my-provider"), true, "my-provider", "my-provider@a-project.iam.gserviceaccount.com", providerServiceAccountOwnedBy,
	)
	require.NoError(t, err)
	assert.True(t, deletable)
}

// a delete re-run after a partial one has to be able to finish
func TestGcpServiceAccountDeletable_MissingAccountIsNothingToDo(t *testing.T) {
	deletable, err := gcpServiceAccountDeletable(
		nil, false, "my-provider", "my-provider@a-project.iam.gserviceaccount.com", providerServiceAccountOwnedBy,
	)
	require.NoError(t, err)
	assert.False(t, deletable)
}

// an account Threeport did not create is refused rather than stripped
func TestGcpServiceAccountDeletable_UnownedAccountIsRefused(t *testing.T) {
	unowned := &iam.ServiceAccount{
		Email:       "my-provider@a-project.iam.gserviceaccount.com",
		Description: "created by hand for the data team",
	}

	deletable, err := gcpServiceAccountDeletable(
		unowned, true, "my-provider", unowned.Email, providerServiceAccountOwnedBy,
	)
	require.Error(t, err)
	assert.False(t, deletable)
	assert.Contains(t, err.Error(), "not created by Threeport")
}

// TestGcpServiceAccountDeletable_TruncationCollision covers an account that is
// at the address a name derives, but is another name's.
//
// Derived IDs are hashed so two names do not share one, but a hash can still
// collide, and a freed address can be taken by an account Threeport never made.
// The ownership marker carries the full provider name, which is what separates
// them.
func TestGcpServiceAccountDeletable_TruncationCollision(t *testing.T) {
	first := "a-very-long-threeport-provider-name-one"
	second := "a-very-long-threeport-provider-name-two"

	// deleting the second must not touch the account the first owns
	deletable, err := gcpServiceAccountDeletable(
		ownedServiceAccount(first), true, second, "shared@a-project.iam.gserviceaccount.com", providerServiceAccountOwnedBy,
	)
	require.Error(t, err)
	assert.False(t, deletable)
}

// TestProviderServiceAccountOwnedBy_RecognizesLegacyDescription covers accounts created
// before the ownership marker existed.
//
// Their description names the provider but carries no marker. Without
// recognizing it, a provider created by an earlier version could never be
// deleted: the check would refuse its own account and leave it, and the
// project's bindings, in place.
func TestProviderServiceAccountOwnedBy_RecognizesLegacyDescription(t *testing.T) {
	legacy := &iam.ServiceAccount{
		Description: "Service account for Threeport GcpProvider my-provider to manage GCP resources",
	}

	assert.True(t, providerServiceAccountOwnedBy(legacy, "my-provider"))

	// it still names one provider, so it does not vouch for another
	assert.False(t, providerServiceAccountOwnedBy(legacy, "other-provider"))
}

// TestGcpServiceAccountDeletable_LegacyAccount covers deleting one end to end
// through the gate.
func TestGcpServiceAccountDeletable_LegacyAccount(t *testing.T) {
	legacy := &iam.ServiceAccount{
		Email:       "my-provider@a-project.iam.gserviceaccount.com",
		Description: "Service account for Threeport GcpProvider my-provider to manage GCP resources",
	}

	deletable, err := gcpServiceAccountDeletable(legacy, true, "my-provider", legacy.Email, providerServiceAccountOwnedBy)
	require.NoError(t, err)
	assert.True(t, deletable)
}

// TestClassifyServiceAccountGet covers how a read of the account is taken.
func TestClassifyServiceAccountGet(t *testing.T) {
	account := &iam.ServiceAccount{Email: "my-provider@a-project.iam.gserviceaccount.com"}

	t.Run("a successful read is present", func(t *testing.T) {
		got, found, err := classifyServiceAccountGet(account, nil)
		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, account, got)
	})

	t.Run("a not found is absent rather than a failure", func(t *testing.T) {
		_, found, err := classifyServiceAccountGet(nil, status.Error(codes.NotFound, "no such account"))
		require.NoError(t, err)
		assert.False(t, found)
	})

	// taking this for absence would carry the delete on against an account it
	// could not check, which is the whole thing the read is there to prevent
	t.Run("any other failure is returned, not read as absent", func(t *testing.T) {
		_, found, err := classifyServiceAccountGet(nil, errors.New("the IAM API is unreachable"))
		require.Error(t, err)
		assert.False(t, found)
	})

	t.Run("a permission denied is a failure, not absence", func(t *testing.T) {
		_, found, err := classifyServiceAccountGet(nil, status.Error(codes.PermissionDenied, "denied"))
		require.Error(t, err)
		assert.False(t, found)
	})
}

// TestGcpServiceAccountDeletable_MissingAccountCannotBeVouchedFor states what
// the gate refuses to assume.
//
// With no account there is nothing to read ownership from, and the derived email
// is not proof of it: a hash can collide and a freed address can be retaken. So a missing
// account is not deletable and not something to strip bindings from either -
// leaving a dangling binding is recoverable, removing another provider's is not.
func TestGcpServiceAccountDeletable_MissingAccountCannotBeVouchedFor(t *testing.T) {
	second := "a-very-long-threeport-provider-name-two"

	// deleting the second finds no account, and must not conclude the shared
	// email's bindings are its to remove
	deletable, err := gcpServiceAccountDeletable(
		nil, false, second, "shared@a-project.iam.gserviceaccount.com", providerServiceAccountOwnedBy,
	)
	require.NoError(t, err)
	assert.False(t, deletable)
}

// TestRequireServiceAccountEmail covers the guard in front of the workload
// identity binding.
//
// Without it an empty email builds "projects/<project>/serviceAccounts/" and
// GCP answers 404 about a resource that names nothing - after the cluster's
// network, control plane and node pool are already provisioned.
func TestRequireServiceAccountEmail(t *testing.T) {
	t.Run("a known account passes", func(t *testing.T) {
		infra := &KubernetesRuntimeInfraGKE{
			ProjectID:           "a-project",
			ServiceAccountEmail: "threeport@a-project.iam.gserviceaccount.com",
		}
		require.NoError(t, infra.requireServiceAccountEmail())
	})

	t.Run("an unknown account says so rather than asking GCP", func(t *testing.T) {
		infra := &KubernetesRuntimeInfraGKE{ProjectID: "a-project"}

		err := infra.requireServiceAccountEmail()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no account to name")
	})
}

// TestWorkloadIdentityMembers_NameNoRuntime states why deleting a runtime does
// not revoke the workload identity grant.
//
// The member names the project, the control plane namespace and the controller
// service accounts, nothing about the runtime. Two runtimes in one project
// produce the same member, so revoking on a delete would take the grant away
// from the ones still running. The grant belongs to the control plane, which
// outlives any runtime it creates.
func TestWorkloadIdentityMembers_NameNoRuntime(t *testing.T) {
	first := &KubernetesRuntimeInfraGKE{RuntimeInstanceName: "runtime-one", ProjectID: "a-project"}
	second := &KubernetesRuntimeInfraGKE{RuntimeInstanceName: "runtime-two", ProjectID: "a-project"}

	pool := fmt.Sprintf(workloadIdentityPoolFormat, "a-project")
	assert.Equal(
		t,
		first.getWorkloadIdentityMembers(pool),
		second.getWorkloadIdentityMembers(pool),
		"two runtimes in one project share the grant, so it is not one runtime's to revoke",
	)

	joined := strings.Join(first.getWorkloadIdentityMembers(pool), " ")
	assert.NotContains(t, joined, "runtime-one")
	assert.Contains(t, joined, "control-plane-controller")
	// the controller that bootstraps a new cluster has to be able to
	// impersonate the account its service account is annotated with
	assert.Contains(t, joined, "kubernetes-runtime-controller")
	assert.Contains(t, joined, "gcp-controller")
	custom := &KubernetesRuntimeInfraGKE{WorkloadIdentityNamespace: "replacement"}
	assert.Contains(
		t,
		strings.Join(custom.getWorkloadIdentityMembers(pool), " "),
		"[replacement/control-plane-controller]",
	)
}

// TestGcpServiceAccountDeletable_RuntimeDeleteRefusesProviderAccount covers the
// collision between a runtime and a GcpProvider of one name.
//
// Both derive threeport-svc-<name>, and the ownership marker in the description
// is the same for both, so a check on the marker alone takes the provider's
// account for the runtime's. Deleting the runtime would then strip the
// provider's project roles and delete its account, and the provider's stored key
// would stop working.
func TestGcpServiceAccountDeletable_RuntimeDeleteRefusesProviderAccount(t *testing.T) {
	name := "dev"
	providerAccount := ownedServiceAccount(name)
	require.True(
		t, strings.HasSuffix(providerAccount.Description, GcpOwnershipDescription(name)),
		"this test is meaningless unless the marker alone vouches for the account",
	)

	deletable, err := gcpServiceAccountDeletable(
		providerAccount, true, name, providerAccount.Email, runtimeServiceAccountOwnedBy,
	)
	require.Error(t, err)
	assert.False(t, deletable)
	assert.Contains(t, err.Error(), "not created by Threeport")
}

// TestGcpServiceAccountDeletable_ProviderDeleteRefusesRuntimeAccount is the same
// collision from the other side: deleting a GcpProvider must not take an account
// the GKE bootstrap made for a runtime of the same name.
func TestGcpServiceAccountDeletable_ProviderDeleteRefusesRuntimeAccount(t *testing.T) {
	name := "dev"
	runtimeAccount := &iam.ServiceAccount{
		Email:       "threeport-svc-dev@a-project.iam.gserviceaccount.com",
		Description: gkeServiceAccountDescription(name),
	}

	deletable, err := gcpServiceAccountDeletable(
		runtimeAccount, true, name, runtimeAccount.Email, providerServiceAccountOwnedBy,
	)
	require.Error(t, err)
	assert.False(t, deletable)
}

// TestRuntimeServiceAccountOwnedBy covers what the runtime delete accepts.
func TestRuntimeServiceAccountOwnedBy(t *testing.T) {
	name := "threeport-my-cp"

	t.Run("its own account", func(t *testing.T) {
		account := &iam.ServiceAccount{Description: gkeServiceAccountDescription(name)}
		assert.True(t, runtimeServiceAccountOwnedBy(account, name))
	})

	// without this, tptctl down on an install made before the ownership marker
	// would refuse its own account and strand it with its project roles
	t.Run("an account from before the ownership marker", func(t *testing.T) {
		account := &iam.ServiceAccount{Description: legacyGkeServiceAccountDescription(name)}
		assert.True(t, runtimeServiceAccountOwnedBy(account, name))
		assert.False(t, runtimeServiceAccountOwnedBy(account, "other-runtime"))
	})

	t.Run("another runtime's account", func(t *testing.T) {
		account := &iam.ServiceAccount{Description: gkeServiceAccountDescription("other-runtime")}
		assert.False(t, runtimeServiceAccountOwnedBy(account, name))
	})

	t.Run("a provider's account of the same name", func(t *testing.T) {
		assert.False(t, runtimeServiceAccountOwnedBy(ownedServiceAccount(name), name))
		assert.False(t, runtimeServiceAccountOwnedBy(
			&iam.ServiceAccount{Description: legacyGcpServiceAccountDescription(name)}, name,
		))
	})

	t.Run("a hand-made or missing account", func(t *testing.T) {
		assert.False(t, runtimeServiceAccountOwnedBy(&iam.ServiceAccount{Description: "someone else"}, name))
		assert.False(t, runtimeServiceAccountOwnedBy(nil, name))
	})
}

// TestProviderServiceAccountOwnedBy covers the provider side of the same split.
func TestProviderServiceAccountOwnedBy(t *testing.T) {
	name := "my-provider"

	assert.True(t, providerServiceAccountOwnedBy(ownedServiceAccount(name), name))
	assert.False(t, providerServiceAccountOwnedBy(ownedServiceAccount(name), "other-provider"))
	assert.False(t, providerServiceAccountOwnedBy(
		&iam.ServiceAccount{Description: gkeServiceAccountDescription(name)}, name,
	))
	assert.False(t, providerServiceAccountOwnedBy(
		&iam.ServiceAccount{Description: legacyGkeServiceAccountDescription(name)}, name,
	))
	assert.False(t, providerServiceAccountOwnedBy(nil, name))
}

// TestGcpProviderServiceAccountDescription_MatchesWhatTheCreatePathWrites keeps
// the description the delete compares against the one create writes.
func TestGcpProviderServiceAccountDescription_MatchesWhatTheCreatePathWrites(t *testing.T) {
	name := "my-provider"

	assert.Equal(t, ownedServiceAccount(name).Description, gcpProviderServiceAccountDescription(name))
}
