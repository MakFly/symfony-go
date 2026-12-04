package validator

import (
	"math"
	"reflect"
	"regexp"
	"strings"
	"sync"
)

func messageOr(message, fallback string) string {
	if message != "" {
		return message
	}
	return fallback
}

// NotBlank requires a value that is not blank: not null, not false, not an
// empty string and not an empty collection. As in Symfony, the number 0 and
// the string "0" are not blank.
//
// Symfony: Assert\NotBlank.
type NotBlank struct {
	// Message overrides "This value should not be blank.".
	Message string
	// AllowNil accepts null values. Symfony: allowNull.
	AllowNil bool
	// Normalizer is applied to strings before the check, for example
	// strings.TrimSpace.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c NotBlank) Validate(value any, ctx *Context) {
	null := isNull(value)
	if null && c.AllowNil {
		return
	}
	blank := null
	if !null {
		rv, _ := indirectValue(value)
		switch rv.Kind() {
		case reflect.String:
			s := rv.String()
			if c.Normalizer != nil {
				s = c.Normalizer(s)
			}
			blank = s == ""
		case reflect.Bool:
			blank = !rv.Bool()
		case reflect.Slice, reflect.Array, reflect.Map:
			blank = rv.Len() == 0
		}
	}
	if blank {
		ctx.BuildViolation(messageOr(c.Message, "This value should not be blank.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetCode(CodeNotBlankIsBlank).
			Add()
	}
}

// Blank requires a null value or an empty string.
//
// Symfony: Assert\Blank.
type Blank struct {
	// Message overrides "This value should be blank.".
	Message string
}

// Validate implements [Constraint].
func (c Blank) Validate(value any, ctx *Context) {
	if isNull(value) {
		return
	}
	if rv, _ := indirectValue(value); rv.Kind() == reflect.String && rv.Len() == 0 {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be blank.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetCode(CodeBlankNotBlank).
		Add()
}

// NotNull requires a value that is not null: not a nil pointer, interface,
// slice or map. A value of a type that cannot be nil always passes.
//
// Symfony: Assert\NotNull.
type NotNull struct {
	// Message overrides "This value should not be null.".
	Message string
}

// Validate implements [Constraint].
func (c NotNull) Validate(value any, ctx *Context) {
	if !isNull(value) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should not be null.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetCode(CodeNotNullIsNull).
		Add()
}

// IsNull requires a null value: a nil pointer, interface, slice or map.
//
// Symfony: Assert\IsNull.
type IsNull struct {
	// Message overrides "This value should be null.".
	Message string
}

// Validate implements [Constraint].
func (c IsNull) Validate(value any, ctx *Context) {
	if isNull(value) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be null.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetCode(CodeIsNullNotNull).
		Add()
}

// IsTrue requires true. As in Symfony, the integer 1 and the string "1" are
// accepted as well, and null is ignored.
//
// Symfony: Assert\IsTrue.
type IsTrue struct {
	// Message overrides "This value should be true.".
	Message string
}

// Validate implements [Constraint].
func (c IsTrue) Validate(value any, ctx *Context) {
	rv, ok := indirectValue(value)
	if !ok || isBoolean(rv, true) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be true.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetCode(CodeIsTrueNotTrue).
		Add()
}

// IsFalse requires false. As in Symfony, the integer 0 and the string "0" are
// accepted as well, and null is ignored.
//
// Symfony: Assert\IsFalse.
type IsFalse struct {
	// Message overrides "This value should be false.".
	Message string
}

// Validate implements [Constraint].
func (c IsFalse) Validate(value any, ctx *Context) {
	rv, ok := indirectValue(value)
	if !ok || isBoolean(rv, false) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be false.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetCode(CodeIsFalseNotFalse).
		Add()
}

// isBoolean reports whether rv is want, or its integer or string form.
func isBoolean(rv reflect.Value, want bool) bool {
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool() == want
	case reflect.String:
		return rv.String() == map[bool]string{true: "1", false: "0"}[want]
	}
	switch n, _ := numberOf(rv); {
	case rv.CanInt():
		return want && n.i == 1 || !want && n.i == 0
	case rv.CanUint():
		return want && n.u == 1 || !want && n.u == 0
	}
	return false
}

// Type requires a value of one of the given types. It is mostly useful on
// values of type any, such as decoded JSON, to tell strings, booleans,
// numbers, arrays and objects apart. Null is ignored.
//
// The check is on the Go type, as PHP's is_int() is on the PHP type. A JSON
// number decoded into any is a float64, also when it is written 3, so
// Type{Type: "int"} rejects every number of decoded JSON (PHP's json_decode
// gives an int for 3). To require an integer there, use
//
//	validator.Sequentially{Constraints: []validator.Constraint{
//		validator.Type{Type: "number"}, validator.DivisibleBy{Value: 1},
//	}}
//
// or declare the field with an integer type, which encoding/json refuses to
// fill with 3.5.
//
// The type names are the ones of Symfony, mapped to Go kinds:
//
//   - "bool", "boolean"
//   - "int", "integer", "long": any signed or unsigned integer kind
//   - "float", "double", "real": float32 and float64
//   - "number" (an integer or a float that is not NaN), "finite-float",
//     "finite-number"
//   - "numeric": a number, or a string holding a decimal number
//   - "string", "scalar" (bool, number or string)
//   - "array", "iterable", "countable" (slice, array or map), "list" (slice
//     or array), "associative_array" (map)
//   - "object" (struct), "callable" (func)
//   - "alnum", "alpha", "cntrl", "digit", "graph", "lower", "print", "punct",
//     "space", "upper", "xdigit": a non-empty ASCII string of that class
//
// Any other name is compared with the Go type of the value, as printed by
// reflect.Type.String: "time.Time", "main.Invoice".
//
// Symfony: Assert\Type.
type Type struct {
	// Type is the accepted type.
	Type string
	// Types lists additional accepted types; the value must be of one of them.
	Types []string
	// Message overrides "This value should be of type {{ type }}.".
	Message string
}

// Validate implements [Constraint].
func (c Type) Validate(value any, ctx *Context) {
	types := c.Types
	if c.Type != "" {
		types = append([]string{c.Type}, c.Types...)
	}
	if len(types) == 0 {
		ctx.invalidDefinition("Type", "either Type or Types must be set")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	for _, name := range types {
		if isOfType(rv, name) {
			return
		}
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be of type {{ type }}.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetParameter("{{ type }}", strings.Join(types, "|")).
		SetCode(CodeTypeInvalid).
		Add()
}

var numericString = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\s*[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
})

func isOfType(rv reflect.Value, name string) bool {
	n, isNumber := numberOf(rv)
	kind := rv.Kind()
	switch strings.ToLower(name) {
	case "bool", "boolean":
		return kind == reflect.Bool
	case "int", "integer", "long":
		return isNumber && n.kind != numberFloat
	case "float", "double", "real":
		return isNumber && n.kind == numberFloat
	case "number":
		return isNumber && !n.isNaN()
	case "finite-float":
		return isNumber && n.kind == numberFloat && !n.isNaN() && !math.IsInf(n.f, 0)
	case "finite-number":
		return isNumber && !n.isNaN() && !(n.kind == numberFloat && math.IsInf(n.f, 0))
	case "numeric":
		return isNumber || kind == reflect.String && numericString().MatchString(rv.String())
	case "string":
		return kind == reflect.String
	case "scalar":
		return isNumber || kind == reflect.Bool || kind == reflect.String
	case "array", "iterable", "countable":
		return kind == reflect.Slice || kind == reflect.Array || kind == reflect.Map
	case "list":
		return kind == reflect.Slice || kind == reflect.Array
	case "associative_array":
		return kind == reflect.Map
	case "object":
		return kind == reflect.Struct
	case "callable":
		return kind == reflect.Func
	}
	if class := characterClass(strings.ToLower(name)); class != nil {
		return kind == reflect.String && rv.Len() > 0 && !strings.ContainsFunc(rv.String(), func(r rune) bool { return !class(r) })
	}
	return rv.Type().String() == name
}

// characterClass returns the ASCII class of the PHP ctype function of that
// name, or nil.
func characterClass(name string) func(rune) bool {
	switch name {
	case "alnum":
		return func(r rune) bool { return isDigit(r) || isLower(r) || isUpper(r) }
	case "alpha":
		return func(r rune) bool { return isLower(r) || isUpper(r) }
	case "cntrl":
		return func(r rune) bool { return r < 0x20 || r == 0x7f }
	case "digit":
		return isDigit
	case "graph":
		return func(r rune) bool { return r > 0x20 && r < 0x7f }
	case "lower":
		return isLower
	case "print":
		return func(r rune) bool { return r >= 0x20 && r < 0x7f }
	case "punct":
		return func(r rune) bool { return r > 0x20 && r < 0x7f && !isDigit(r) && !isLower(r) && !isUpper(r) }
	case "space":
		return func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' }
	case "upper":
		return isUpper
	case "xdigit":
		return isHexDigit
	}
	return nil
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }
func isLower(r rune) bool { return r >= 'a' && r <= 'z' }
func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func isHexDigit(r rune) bool {
	return isDigit(r) || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}
