package validator

import (
	"fmt"
	"reflect"
)

// Metadata collects the constraints of one struct instance. A [Validator]
// creates it and passes it to [Constrained.Constraints]; the zero value is
// not usable.
//
// Symfony: ClassMetadata.
type Metadata struct {
	target  reflect.Value
	namer   func(reflect.StructField) string
	entries []metadataEntry
	err     error
}

// metadataEntry is one Property or Class call. Entries are applied in the
// order they were declared.
type metadataEntry struct {
	property    bool
	path        string
	field       reflect.Value
	constraints []Constraint
}

// maxEmbeddingDepth bounds the search through embedded pointers, which can
// form a cycle.
const maxEmbeddingDepth = 32

// Property adds constraints to a field of the struct being validated.
//
// fieldPtr must point to that field: &s.Email inside func (s *SignUp)
// Constraints. The field is identified by its address and type, so fields of
// embedded structs (&s.Base.ID or the promoted &s.ID) and of nested structs
// held by value (&s.Address.City, reported at "address.city") work as well.
// Any other pointer makes [Validator.Validate] return a *[MetadataError].
//
// Symfony: ClassMetadata::addPropertyConstraint().
func (m *Metadata) Property(fieldPtr any, constraints ...Constraint) *Metadata {
	if m.err != nil {
		return m
	}
	if !m.target.IsValid() {
		m.err = &MetadataError{Reason: "Property called on a Metadata that was not created by a Validator"}
		return m
	}
	ptr := reflect.ValueOf(fieldPtr)
	if !ptr.IsValid() || ptr.Kind() != reflect.Pointer || ptr.IsNil() {
		m.err = &MetadataError{Type: m.target.Type(), Reason: fmt.Sprintf("Property expects a non-nil pointer to a field, got %T", fieldPtr)}
		return m
	}
	path, ok := m.lookup(m.target, "", ptr.Pointer(), ptr.Type().Elem(), 0)
	if !ok {
		m.err = &MetadataError{Type: m.target.Type(), Reason: fmt.Sprintf(
			"Property was given a %T that does not point to a field of the struct being validated; declare Constraints on the pointer receiver and pass the address of a field, such as &s.Field",
			fieldPtr,
		)}
		return m
	}
	m.entries = append(m.entries, metadataEntry{property: true, path: path, field: ptr.Elem(), constraints: constraints})
	return m
}

// Class adds constraints to the struct as a whole, typically a [Callback]
// holding a rule that spans several fields. The constraints receive a pointer
// to the struct as their value.
//
// Symfony: ClassMetadata::addConstraint().
func (m *Metadata) Class(constraints ...Constraint) *Metadata {
	if m.err != nil {
		return m
	}
	m.entries = append(m.entries, metadataEntry{constraints: constraints})
	return m
}

// lookup finds the field of v located at addr with type typ and returns its
// property path relative to v.
func (m *Metadata) lookup(v reflect.Value, prefix string, addr uintptr, typ reflect.Type, depth int) (string, bool) {
	t := v.Type()
	for i := range t.NumField() {
		field := t.Field(i)
		fv := v.Field(i)
		path := joinPath(prefix, m.namer(field))
		if fv.UnsafeAddr() == addr && field.Type == typ {
			return path, true
		}

		// A field of a nested struct lives inside the memory of that struct.
		inner, innerDepth := fv, depth
		if field.Anonymous && field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct {
			if fv.IsNil() || depth >= maxEmbeddingDepth {
				continue
			}
			inner, innerDepth = fv.Elem(), depth+1
		}
		if inner.Kind() != reflect.Struct {
			continue
		}
		start := inner.UnsafeAddr()
		if addr < start || addr-start >= inner.Type().Size() {
			continue
		}
		if found, ok := m.lookup(inner, path, addr, typ, innerDepth); ok {
			return found, true
		}
	}
	return "", false
}
