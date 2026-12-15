package gen

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixture builds a *Generator with the given per-object data populated on a
// single synthetic ApiObjectGroup. structTags, structEmbeds, and fieldTypes
// describe the model objects under test; embedTypes describes any base types
// they embed (Common, Definition, Instance, Reconciliation) that the
// validator needs to flatten in. Only the fields ValidateTags reads are
// populated.
func fixture(
	structTags map[string]map[string]map[string]string,
	structEmbeds map[string][]string,
	fieldTypes map[string]map[string]string,
	embedTypes map[string]map[string]map[string]string,
) *Generator {
	apiObjects := make([]*ApiObject, 0, len(structTags))
	for name := range structTags {
		apiObjects = append(apiObjects, &ApiObject{TypeName: name})
	}
	return &Generator{
		ApiObjectGroups: []ApiObjectGroup{{
			ApiObjects:   apiObjects,
			StructTags:   structTags,
			StructEmbeds: structEmbeds,
			FieldTypes:   fieldTypes,
		}},
		EmbedTypes: embedTypes,
	}
}

// tag is a terse helper for fixture tag maps. Pass alternating key/value
// pairs: tag("validate", "required", "gorm", "not null").
func tag(kv ...string) map[string]string {
	m := make(map[string]string, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// TestValidateTags_Valid covers a fully compliant struct.
// Example:
//
//	type Foo struct {
//	    Name *string `validate:"required"`
//	}
//
// Expected: no error.
func TestValidateTags_Valid(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Name": tag("validate", "required")},
		},
		nil, nil, nil,
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_Absent accepts the value of a field a controller sets.
// Example:
//
//	type Foo struct {
//	    ComponentID *uint `validate:"absent"`
//	}
//
// Expected: no error.
func TestValidateTags_Absent(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"ComponentID": tag("validate", "absent")},
		},
		nil, nil, nil,
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_BogusValidateValue rejects unknown validate-tag values.
// Example:
//
//	type Foo struct {
//	    Name *string `validate:"mandatory"`
//	}
//
// Expected: error citing the invalid value "mandatory".
func TestValidateTags_BogusValidateValue(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Name": tag("validate", "mandatory")},
		},
		nil, nil, nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mandatory")
}

// TestValidateTags_BogusEncryptValue rejects encrypt-tag values other than
// "true".
// Example:
//
//	type Foo struct {
//	    Token *string `validate:"required" encrypt:"false"`
//	}
//
// Expected: error citing encrypt:"false".
func TestValidateTags_BogusEncryptValue(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Token": tag("validate", "required", "encrypt", "false")},
		},
		nil, nil, nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "encrypt")
}

// TestValidateTags_QueryTagRejected rejects any field carrying an
// explicit query tag. URL parameter keys derive from the lowercased Go
// field name, so an override is redundant and a silent rename hazard.
// Example:
//
//	type Foo struct {
//	    Name *string `query:"name" validate:"required"`
//	}
//
// Expected: error citing the query tag.
func TestValidateTags_QueryTagRejected(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Name": tag("validate", "required", "query", "name")},
		},
		nil, nil, nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "query tag is not allowed")
}

// TestValidateTags_PersistTagInvalidValue rejects any persist-tag value
// other than "false".
// Example:
//
//	type Foo struct {
//	    X *string `persist:"true" validate:"optional"`
//	}
//
// Expected: error citing persist:"true".
func TestValidateTags_PersistTagInvalidValue(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"X": tag("validate", "optional", "persist", "true")},
		},
		nil, nil, nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "persist")
}

// TestValidateTags_BogusRelationshipKind rejects relationship-tag values
// whose kind isn't a known relationship type.
// Example:
//
//	type Foo struct {
//	    BarID *uint `validate:"required" relationship:"unknown"`
//	}
//
// Expected: error citing the invalid kind.
func TestValidateTags_BogusRelationshipKind(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarID": tag("validate", "required", "relationship", "unknown")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarID": "*uint"},
		},
		nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown")
}

// TestValidateTags_RelationshipNonUintField rejects a relationship tag on a
// field whose Go type isn't *uint (relationship-tagged fields are emitted as
// foreign-key columns).
// Example:
//
//	type Foo struct {
//	    BarName *string `validate:"required" relationship:"requires"`
//	}
//
// Expected: error citing the wrong field type.
func TestValidateTags_RelationshipNonUintField(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarName": tag("validate", "required", "relationship", "requires")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarName": "*string"},
		},
		nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "*uint")
}

// TestValidateTags_RelationshipUnknownTypeModifier rejects a relationship
// `type:` modifier pointing to a type not in the registered API set.
// Example:
//
//	type Foo struct {
//	    BarID *uint `validate:"required" relationship:"requires;type:Ghost"`
//	}
//
// (Ghost is not declared anywhere in the fixture.)
// Expected: error citing "unknown API type".
func TestValidateTags_RelationshipUnknownTypeModifier(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarID": tag("validate", "required", "relationship", "requires;type:Ghost")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarID": "*uint"},
		},
		nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown API type")
}

// TestValidateTags_RelationshipKnownTypeModifier accepts a relationship
// `type:` modifier when the named type is in the registered API set. The
// AOR codegen depends on this happy path: a typo in `type:` should fail
// validation (covered by the test above), but a valid `type:` must pass
// so downstream emitters can read it as the source of truth.
// Example:
//
//	type Foo struct {
//	    SomeID *uint `validate:"required" relationship:"requires;type:Bar"`
//	}
//	type Bar struct { ... }
//
// (Bar IS declared in the fixture so it's in knownTypes.)
// Expected: no error.
func TestValidateTags_RelationshipKnownTypeModifier(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"SomeID": tag("validate", "required", "relationship", "requires;type:Bar")},
			"Bar": {"Name": tag("validate", "required")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"SomeID": "*uint"},
		},
		nil,
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_RelationshipUnknownModifierKey rejects a relationship
// modifier whose key isn't the supported "type:".
// Example:
//
//	type Foo struct {
//	    BarID *uint `validate:"required" relationship:"requires;bogus:Foo"`
//	}
//
// Expected: error citing the unknown modifier key.
func TestValidateTags_RelationshipUnknownModifierKey(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarID": tag("validate", "required", "relationship", "requires;bogus:Foo")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarID": "*uint"},
		},
		nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown relationship modifier key")
}

// TestValidateTags_RelationshipMalformedModifier rejects a modifier entry
// that doesn't follow the key:value form.
// Example:
//
//	type Foo struct {
//	    BarID *uint `validate:"required" relationship:"requires;noColon"`
//	}
//
// Expected: error citing the malformed modifier.
func TestValidateTags_RelationshipMalformedModifier(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarID": tag("validate", "required", "relationship", "requires;noColon")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarID": "*uint"},
		},
		nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "malformed relationship modifier")
}

// TestValidateTags_ModuleModeAllowsUnknownType confirms module mode skips
// the "unknown API type" check for relationship type modifiers. Modules
// reference types declared in the imported threeport core package, which
// the Go compiler will verify at build time, so the codegen-side check is
// intentionally relaxed.
// Example: same as TestValidateTags_RelationshipUnknownTypeModifier above,
// but with g.Module = true.
//
// Expected: no error.
func TestValidateTags_ModuleModeAllowsUnknownType(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"BarID": tag("validate", "required", "relationship", "requires;type:Ghost")},
		},
		nil,
		map[string]map[string]string{
			"Foo": {"BarID": "*uint"},
		},
		nil,
	)
	g.Module = true
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_StableErrorOrdering verifies the validator's output is
// deterministic across runs. Map iteration over StructTags and EmbedTypes
// is randomized by Go; the trailing sort.Strings(problems) normalizes the
// final message. A regression that removes the sort would surface here.
// Example: two unrelated validate-tag errors. Running ValidateTags multiple
// times must produce the same error string.
func TestValidateTags_StableErrorOrdering(t *testing.T) {
	build := func() *Generator {
		return fixture(
			map[string]map[string]map[string]string{
				"Alpha": {"X": tag("validate", "wrong1")},
				"Beta":  {"Y": tag("validate", "wrong2")},
			},
			nil, nil, nil,
		)
	}
	first := build().ValidateTags().Error()
	for i := 0; i < 25; i++ {
		assert.Equal(t, first, build().ValidateTags().Error(),
			"problem-message ordering must be stable across runs")
	}
}

// TestValidateTags_RejectsNonStandardEmbed enforces the api-type embed
// whitelist. Models may only embed Common, Definition, Instance, or
// Reconciliation; anything else surfaces an error so model authors and
// readers can rely on a flat, one-level embed model.
// Example:
//
//	type Random struct { ... }
//	type Foo struct {
//	    Random // not in {Common, Definition, Instance, Reconciliation}
//	}
//
// Expected: error citing the disallowed embed.
func TestValidateTags_RejectsNonStandardEmbed(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {},
		},
		map[string][]string{"Foo": {"Random"}},
		nil,
		map[string]map[string]map[string]string{
			"Random": {"X": tag("validate", "optional")},
		},
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Foo embeds Random")
	assert.Contains(t, err.Error(), "Common, Definition, Instance, or Reconciliation")
}

// TestValidateTags_SupportServiceRequiresRuntime rejects a support service
// embed on an object that has no KubernetesRuntimeInstanceID.
// Example:
//
//	type FooInstance struct {
//	    SupportServiceSecrets `mapstructure:",squash"`
//	}
//
// Expected: error citing SupportServiceSecrets and KubernetesRuntimeInstanceID.
func TestValidateTags_SupportServiceRequiresRuntime(t *testing.T) {
	// build an instance that embeds a support service and declares no runtime id
	g := fixture(
		map[string]map[string]map[string]string{
			"FooInstance": {},
		},
		map[string][]string{"FooInstance": {"SupportServiceSecrets"}},
		nil,
		nil,
	)

	// reject the missing runtime id
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FooInstance embeds SupportServiceSecrets and requires KubernetesRuntimeInstanceID")
}

// TestValidateTags_SupportServiceOnDefinition rejects a support service
// embed on an object that is not an instance.
// Example:
//
//	type FooDefinition struct {
//	    SupportServiceIngress `mapstructure:",squash"`
//	    KubernetesRuntimeInstanceID *uint `validate:"optional"`
//	}
//
// Expected: error citing FooDefinition and the instance requirement.
func TestValidateTags_SupportServiceOnDefinition(t *testing.T) {
	// build a definition that embeds a support service and declares a runtime id
	g := fixture(
		map[string]map[string]map[string]string{
			"FooDefinition": {
				"KubernetesRuntimeInstanceID": tag("validate", "optional"),
			},
		},
		map[string][]string{"FooDefinition": {"SupportServiceIngress"}},
		nil,
		nil,
	)

	// reject the embed
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FooDefinition embeds SupportServiceIngress: a support service embed belongs on an instance")
}

// TestValidateTags_SupportServiceWithRuntime accepts a support service embed
// when the object declares KubernetesRuntimeInstanceID.
// Example:
//
//	type FooInstance struct {
//	    SupportServiceIngress `mapstructure:",squash"`
//	    KubernetesRuntimeInstanceID *uint `validate:"optional"`
//	}
//
// Expected: no error.
func TestValidateTags_SupportServiceWithRuntime(t *testing.T) {
	// build an instance that embeds every support service and declares a runtime id
	g := fixture(
		map[string]map[string]map[string]string{
			"FooInstance": {
				"KubernetesRuntimeInstanceID": tag("validate", "optional"),
			},
		},
		map[string][]string{"FooInstance": {
			"SupportServiceIngress",
			"SupportServiceCertificates",
			"SupportServiceSecrets",
			"SupportServiceDatabase",
		}},
		nil,
		nil,
	)

	// accept the embeds
	assert.NoError(t, g.ValidateTags())
}

// TestParseModelFile_SelectorEmbed records a package-qualified embed by its type name.
// Example:
//
//	tpapi.SupportServiceIngress `mapstructure:",squash"`
//
// Expected: the embed list holds SupportServiceIngress.
func TestParseModelFile_SelectorEmbed(t *testing.T) {
	// write a model that embeds a support service through a package selector
	dir := t.TempDir()
	path := filepath.Join(dir, "model.go")
	source := "package v0\n" +
		"type Foo struct {\n" +
		"\ttpapi.SupportServiceIngress `mapstructure:\",squash\"`\n" +
		"\ttpapi.SupportServiceCertificates `mapstructure:\",squash\"`\n" +
		"\ttpapi.SupportServiceSecrets `mapstructure:\",squash\"`\n" +
		"\ttpapi.SupportServiceDatabase `mapstructure:\",squash\"`\n" +
		"\tKubernetesRuntimeInstanceID *uint `validate:\"optional\"`\n" +
		"}\n"
	require.NoError(t, os.WriteFile(path, []byte(source), 0o644))

	// record the type name after the package selector
	_, _, embeds, err := ParseModelFile(path)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"SupportServiceIngress",
		"SupportServiceCertificates",
		"SupportServiceSecrets",
		"SupportServiceDatabase",
	}, embeds["Foo"])
}

// TestHasFieldWithTagValue_Match returns true when any field on the
// object carries the requested tag value. Mirrors the persist:"false"
// case that drives the reconciler's skip-getLatest behavior.
func TestHasFieldWithTagValue_Match(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {
				"Name": tag("validate", "required"),
				"Data": tag("validate", "required", "persist", "false"),
			},
		},
		nil, nil, nil,
	)
	assert.True(t, g.ApiObjectGroups[0].HasFieldWithTagValue("Foo", "persist", "false"))
}

// TestHasFieldWithTagValue_FieldNameAgnostic confirms the search is
// field-name-agnostic: persist:"false" on a non-Data field is still
// found. This is the behavioral difference from CheckStructTagMap,
// which required the caller to name the field.
func TestHasFieldWithTagValue_FieldNameAgnostic(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {
				"Payload": tag("validate", "required", "persist", "false"),
			},
		},
		nil, nil, nil,
	)
	assert.True(t, g.ApiObjectGroups[0].HasFieldWithTagValue("Foo", "persist", "false"))
}

// TestHasFieldWithTagValue_NoMatch covers the negative cases: missing
// object, missing tag, and present tag with a different value all
// return false.
func TestHasFieldWithTagValue_NoMatch(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {
				"Name": tag("validate", "required"),
				"Data": tag("validate", "required", "persist", "true"),
			},
		},
		nil, nil, nil,
	)
	group := g.ApiObjectGroups[0]
	assert.False(t, group.HasFieldWithTagValue("Bar", "persist", "false"), "missing object")
	assert.False(t, group.HasFieldWithTagValue("Foo", "encrypt", "true"), "tag key absent")
	assert.False(t, group.HasFieldWithTagValue("Foo", "persist", "false"), "tag present with wrong value")
}

// namedFixture builds a Generator with one named object carrying gormTag.
func namedFixture(gormTag string) *Generator {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Name": tag("json", ",omitempty", "validate", "required", "gorm", gormTag)},
		},
		nil, nil, nil,
	)
	g.ApiObjectGroups[0].ApiObjects[0].NameField = true
	return g
}

// TestValidateTags_AcceptsScopedUniqueNameIndex covers a Name uniqueIndex scoped to undeleted rows.
func TestValidateTags_AcceptsScopedUniqueNameIndex(t *testing.T) {
	assert.NoError(t, namedFixture(nameIndexTag).ValidateTags())
}

// TestValidateTags_RejectsUnscopedNameIndex covers a Name uniqueIndex without a where clause.
func TestValidateTags_RejectsUnscopedNameIndex(t *testing.T) {
	err := namedFixture("not null;uniqueIndex").ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Foo.Name")
	assert.Contains(t, err.Error(), "undeleted")
}

// TestValidateTags_AcceptsNameFieldWithNoIndex covers a Name field with no uniqueIndex.
func TestValidateTags_AcceptsNameFieldWithNoIndex(t *testing.T) {
	assert.NoError(t, namedFixture("not null").ValidateTags())
}

// TestValidateTags_RejectsNameIndexMissingTheColon covers uniqueIndex without a colon.
func TestValidateTags_RejectsNameIndexMissingTheColon(t *testing.T) {
	err := namedFixture("not null;uniqueIndex,where:deleted_at IS NULL").ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Foo.Name")
}

// TestValidateTags_AcceptsCompositeScopedNameIndex covers a named unique index.
func TestValidateTags_AcceptsCompositeScopedNameIndex(t *testing.T) {
	tagValue := "not null;uniqueIndex:idx_identity,where:deleted_at IS NULL"
	assert.NoError(t, namedFixture(tagValue).ValidateTags())
}

// TestValidateTags_RejectsUniqueIndexWithUnrelatedWhere covers a uniqueIndex whose where is not undeleted rows.
func TestValidateTags_RejectsUniqueIndexWithUnrelatedWhere(t *testing.T) {
	err := namedFixture("not null;uniqueIndex:,where:active = true").ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Foo.Name")
	assert.Contains(t, err.Error(), "undeleted")
}

// TestValidateTags_AcceptsUniqueIndexWithExtraAndCondition covers a uniqueIndex with an extra AND condition.
func TestValidateTags_AcceptsUniqueIndexWithExtraAndCondition(t *testing.T) {
	tagValue := "not null;uniqueIndex:idx_marries,where:relationship = 'marries' AND deleted_at IS NULL"
	assert.NoError(t, namedFixture(tagValue).ValidateTags())
}

// TestValidateTags_RejectsMixedScopedAndUnscopedUniqueIndex covers a field with one unscoped uniqueIndex among scoped ones.
func TestValidateTags_RejectsMixedScopedAndUnscopedUniqueIndex(t *testing.T) {
	tagValue := "not null;uniqueIndex:idx_a,where:deleted_at IS NULL;uniqueIndex:idx_b"
	err := namedFixture(tagValue).ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Foo.Name")
	assert.Contains(t, err.Error(), "undeleted")
}

// TestValidateTags_AcceptsModuleObjectWithoutNameIndex covers ModuleObject with no uniqueIndex.
func TestValidateTags_AcceptsModuleObjectWithoutNameIndex(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"ModuleObject": {"Name": tag("json", ",omitempty", "validate", "required", "gorm", "not null")},
		},
		nil, nil, nil,
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_AcceptsScopedUniqueIndexOnPath covers Path uniqueIndex scoped to undeleted rows.
func TestValidateTags_AcceptsScopedUniqueIndexOnPath(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"ModuleApiRoute": {"Path": tag("validate", "required", "gorm", nameIndexTag)},
		},
		nil, nil, nil,
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_RejectsUnscopedUniqueIndexOnPath covers Path uniqueIndex without a where clause.
func TestValidateTags_RejectsUnscopedUniqueIndexOnPath(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"ModuleApiRoute": {"Path": tag("validate", "required", "gorm", "not null;uniqueIndex")},
		},
		nil, nil, nil,
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ModuleApiRoute.Path")
	assert.Contains(t, err.Error(), "undeleted")
}

// TestValidateTags_RejectsUnscopedUniqueIndexOnEmbed covers uniqueIndex on an embed field.
func TestValidateTags_RejectsUnscopedUniqueIndexOnEmbed(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {},
		},
		map[string][]string{"Foo": {"Definition"}},
		nil,
		map[string]map[string]map[string]string{
			"Definition": {"Name": tag("validate", "required", "gorm", "not null;uniqueIndex")},
		},
	)
	err := g.ValidateTags()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Definition.Name")
}

// TestValidateTags_AcceptsEmbedWithoutUniqueIndex covers an embed Name with no uniqueIndex.
func TestValidateTags_AcceptsEmbedWithoutUniqueIndex(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {},
		},
		map[string][]string{"Foo": {"Definition"}},
		nil,
		map[string]map[string]map[string]string{
			"Definition": {"Name": tag("validate", "required", "gorm", "not null")},
		},
	)
	assert.NoError(t, g.ValidateTags())
}

// TestValidateTags_SkipsUnresolvableNameField covers a Name field outside the parsed tree.
func TestValidateTags_SkipsUnresolvableNameField(t *testing.T) {
	g := fixture(
		map[string]map[string]map[string]string{
			"Foo": {"Description": tag("json", ",omitempty", "validate", "optional")},
		},
		nil, nil, nil,
	)
	g.Module = true
	g.ApiObjectGroups[0].ApiObjects[0].NameField = true
	assert.NoError(t, g.ValidateTags())
}
