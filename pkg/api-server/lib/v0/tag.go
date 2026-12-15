package v0

import (
	"reflect"

	api_lib "github.com/threeport/threeport/pkg/api/lib/v0"
)

type FieldsByTag struct {
	TagName              string
	Required             []string
	Optional             []string
	OptionalAssociations []string
	// Absent holds the fields a controller sets, which only the control
	// plane may name, and only on an update or replace.
	Absent []string
}

type VersionObject struct {
	Version string `json:"Version" validate:"required"`
	Object  string `json:"Object" validate:"required"`
}

var ObjectTaggedFields = make(map[VersionObject]*FieldsByTag)

// Translate performs translation of object v if needed
func Translate(tagName string, v reflect.Value, tag reflect.StructTag) {
	if !v.CanSet() {
		return
	}
	val := tag.Get(string(api_lib.ValidateTag))
	if val == "" {
		return
	}
}

// ParseStruct parses structure's fields into respective Required, Optional, OptionalAssociations and Absent arrays
func ParseStruct(
	tagName string,
	v reflect.Value,
	tag reflect.StructTag,
	fn func(string, reflect.Value, reflect.StructTag),
	tf map[string]*FieldsByTag,
) {
	v = reflect.Indirect(v)

	switch v.Kind() {
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			switch t.Field(i).Tag.Get(tagName) {
			case string(api_lib.ValidateRequired):
				tf[tagName].Required = append(tf[tagName].Required, t.Field(i).Name)
			case string(api_lib.ValidateOptional):
				tf[tagName].Optional = append(tf[tagName].Optional, t.Field(i).Name)
			case string(api_lib.ValidateOptionalAssociation):
				tf[tagName].OptionalAssociations = append(tf[tagName].OptionalAssociations, t.Field(i).Name)
			case string(api_lib.ValidateAbsent):
				tf[tagName].Absent = append(tf[tagName].Absent, t.Field(i).Name)
			}
			ParseStruct(tagName, v.Field(i), t.Field(i).Tag, fn, tf)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.String {
			for i := 0; i < v.Len(); i++ {
				ParseStruct(tagName, v.Index(i), tag, fn, tf)
			}
		}
	case reflect.String:
		fn(tagName, v, tag)
	}
}
