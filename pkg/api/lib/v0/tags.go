package v0

// TagKey names a struct-tag key recognized by the threeport API schema.
type TagKey string

const (
	RelationshipTag TagKey = "relationship"
	EncryptTag      TagKey = "encrypt"
	PersistTag      TagKey = "persist"
	ValidateTag     TagKey = "validate"
	QueryTag        TagKey = "query"
	JsonTag         TagKey = "json"
	GormTag         TagKey = "gorm"
)

// RelationshipTypeKey is the modifier name in a relationship tag value
// (e.g. `relationship:"requires;type:KubernetesRuntimeInstance"`).
const RelationshipTypeKey = "type"

// Validate is the value space of the "validate" struct tag on API type fields.
type Validate string

const (
	ValidateRequired            Validate = "required"
	ValidateOptional            Validate = "optional"
	ValidateAssociation         Validate = "association"
	ValidateOptionalAssociation Validate = ValidateOptional + "," + ValidateAssociation
	// ValidateAbsent marks a field a controller sets.  A create never names
	// it, and an update or replace names it only when the caller is the
	// control plane: any other request that names it is refused.
	ValidateAbsent Validate = "absent"
)

const (
	EncryptTrue  = "true"
	PersistFalse = "false"
)
