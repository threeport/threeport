package v0

import "reflect"

// OmitAbsentFields sets each field of obj, a pointer to an API object, whose
// validate tag is absent to its zero value, including the fields of an
// embedded struct.  A field a controller sets is refused when a caller other
// than the control plane names it, and the generated client sends every
// non-nil pointer, so a caller that loads an object and writes it back omits
// those fields first.  An update leaves an omitted field as it is stored, and
// so does a replace.
func OmitAbsentFields(obj any) {
	value := reflect.ValueOf(obj)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return
	}
	omitAbsentFields(value.Elem())
}

// omitAbsentFields zeroes the absent fields of a struct value.
func omitAbsentFields(value reflect.Value) {
	if value.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < value.NumField(); i++ {
		field := value.Type().Field(i)
		if field.Anonymous {
			omitAbsentFields(value.Field(i))
			continue
		}
		if field.Tag.Get(string(ValidateTag)) == string(ValidateAbsent) && value.Field(i).CanSet() {
			value.Field(i).Set(reflect.Zero(field.Type))
		}
	}
}
