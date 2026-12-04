package validator

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// Violation describes one failed constraint.
//
// Symfony: ConstraintViolationInterface.
type Violation struct {
	// Message is the rendered message, for example
	// "This value is too short. It should have 12 characters or more.".
	Message string
	// MessageTemplate is the raw template, placeholders and plural forms
	// included. It is the key to use in a translation catalog.
	MessageTemplate string
	// Parameters maps each placeholder of the template, such as "{{ limit }}",
	// to its value. It is nil when the template has no parameter.
	Parameters map[string]string
	// PropertyPath locates the invalid value from the root, in Symfony syntax:
	// "address.city", "tags[2]", "items[0].price", and "" for the root.
	PropertyPath string
	// InvalidValue is the value that failed validation.
	InvalidValue any
	// Code is a machine-readable error code, one of the Code constants for
	// the built-in constraints. It is empty when the constraint sets none.
	Code string
	// Constraint is the constraint that reported the violation.
	Constraint Constraint

	// template is the text Message was rendered from: MessageTemplate after
	// translation and the choice of the plural form, before the parameters
	// are substituted.
	template string
}

// MessageWith renders the message again with params overriding some of the
// parameters of the violation, for example to leave a value out of a message
// shown to someone else:
//
//	v.MessageWith(map[string]string{"{{ compared_value }}": "***"})
//
// It starts from the text Message was rendered from, translated and in the
// right plural form, so that the result only differs from Message by the
// overridden parameters. For a violation that was not reported through a
// [Validator] it renders MessageTemplate instead, or returns Message when
// MessageTemplate is empty. A translator hook that substitutes the
// parameters itself leaves nothing to override.
func (v Violation) MessageWith(params map[string]string) string {
	template := v.template
	if template == "" {
		if v.MessageTemplate == "" {
			return v.Message
		}
		template = v.MessageTemplate
	}
	merged := make(map[string]string, len(v.Parameters)+len(params))
	maps.Copy(merged, v.Parameters)
	maps.Copy(merged, params)
	return replaceParameters(template, merged)
}

// String returns the violation as "path: message", or the message alone for a
// violation on the root value.
func (v Violation) String() string {
	if v.PropertyPath == "" {
		return v.Message
	}
	return v.PropertyPath + ": " + v.Message
}

// MarshalJSON encodes the property path, the message and the code. The
// invalid value and the parameters are left out on purpose: they may hold
// sensitive input such as a password, and the constraint may not be
// serializable.
func (v Violation) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		PropertyPath string `json:"propertyPath"`
		Message      string `json:"message"`
		Code         string `json:"code,omitempty"`
	}{v.PropertyPath, v.Message, v.Code})
}

// ViolationList is the ordered list of violations found by a validation.
//
// Symfony: ConstraintViolationListInterface.
type ViolationList []Violation

// Len returns the number of violations.
func (l ViolationList) Len() int { return len(l) }

// Has reports whether the list contains at least one violation.
func (l ViolationList) Has() bool { return len(l) > 0 }

// ForPath returns the violations whose property path is exactly path. Use ""
// for the violations on the root value.
func (l ViolationList) ForPath(path string) ViolationList {
	var out ViolationList
	for _, v := range l {
		if v.PropertyPath == path {
			out = append(out, v)
		}
	}
	return out
}

// String returns one violation per line, each as "path: message".
func (l ViolationList) String() string {
	var b strings.Builder
	for i, v := range l {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(v.String())
	}
	return b.String()
}

// AsError returns nil when the list is empty, and a *[ValidationFailedError]
// wrapping the list otherwise, so that callers can recover it with errors.As.
func (l ViolationList) AsError() error {
	if len(l) == 0 {
		return nil
	}
	return &ValidationFailedError{Violations: l}
}

// ValidationFailedError is the error form of a non-empty [ViolationList].
//
// Symfony: ValidationFailedException.
type ValidationFailedError struct {
	// Violations is the list of violations, never empty.
	Violations ViolationList
}

// Error implements the error interface.
func (e *ValidationFailedError) Error() string {
	switch len(e.Violations) {
	case 0:
		return "validation failed"
	case 1:
		return "validation failed: " + e.Violations[0].String()
	}
	parts := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		parts[i] = v.String()
	}
	return fmt.Sprintf("validation failed with %d violations: %s", len(parts), strings.Join(parts, "; "))
}
