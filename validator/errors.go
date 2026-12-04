package validator

import (
	"fmt"
	"reflect"
)

// UnexpectedTypeError reports that a constraint was applied to a value whose
// type it does not support, for example [Length] on an int field. It is a
// usage error returned by [Validator.Validate], not a violation.
//
// A value read through an interface, such as a field or an element of type
// any filled by decoding JSON, has a type chosen by the input rather than by
// the program: a wrong type there is reported as the violation "This value
// should be of type {{ type }}." instead, as Symfony does.
//
// Symfony: UnexpectedValueException.
type UnexpectedTypeError struct {
	// Constraint is the name of the constraint, such as "Length".
	Constraint string
	// Expected describes the supported types, such as "a string".
	Expected string
	// Value is the offending value.
	Value any
}

// Error implements the error interface.
func (e *UnexpectedTypeError) Error() string {
	return fmt.Sprintf("%s: expected %s, got %T", e.Constraint, e.Expected, e.Value)
}

// ConstraintDefinitionError reports a constraint that is configured
// incorrectly, for example a [Length] without any bound or a [Regex] whose
// pattern does not compile.
//
// Symfony: ConstraintDefinitionException and MissingOptionsException.
type ConstraintDefinitionError struct {
	// Constraint is the name of the constraint, such as "Length".
	Constraint string
	// Reason explains what is wrong with the definition.
	Reason string
}

// Error implements the error interface.
func (e *ConstraintDefinitionError) Error() string {
	return fmt.Sprintf("%s: %s", e.Constraint, e.Reason)
}

// MetadataError reports an invalid call to [Metadata.Property], typically a
// pointer that does not point to a field of the struct being validated.
type MetadataError struct {
	// Type is the struct type whose Constraints method made the call. It is nil
	// when the Metadata was not created by a Validator.
	Type reflect.Type
	// Reason explains what is wrong with the call.
	Reason string
}

// Error implements the error interface.
func (e *MetadataError) Error() string {
	if e.Type == nil {
		return "metadata: " + e.Reason
	}
	return fmt.Sprintf("metadata of %s: %s", e.Type, e.Reason)
}
