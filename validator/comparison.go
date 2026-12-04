package validator

import (
	"reflect"
)

// Num returns a pointer to n. It gives an optional numeric option a value
// that is distinct from "not set", as in Range{Min: validator.Num(18)}, and
// fills pointer fields in general.
func Num[T ~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr | ~float32 | ~float64](n T) *T {
	return &n
}

// comparison is the shared implementation of the comparison constraints.
//
// Symfony: AbstractComparisonValidator.
type comparison struct {
	name    string
	message string
	code    string
	// accept reports whether the ordering of the value relative to the
	// compared value satisfies the constraint.
	accept func(ordering) bool
	// equality makes values of types that cannot be ordered comparable for
	// equality, with reflect.DeepEqual.
	equality bool
}

func (k comparison) validate(ctx *Context, value, compared any, message string) {
	if compared == nil {
		ctx.invalidDefinition(k.name, "Value must be set")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	cv, ok := indirectValue(compared)
	if !ok {
		// A nil pointer, typically an optional field of the same struct.
		// There is nothing to order against; but a value is never equal to
		// nothing, or omitting the field compared with (a password
		// confirmation) would switch the check off.
		if k.equality && !k.accept(ordUnordered) {
			ctx.BuildViolation(messageOr(message, k.message)).
				SetParameter("{{ value }}", FormatValue(value)).
				SetParameter("{{ compared_value }}", FormatValue(nil)).
				SetParameter("{{ compared_value_type }}", "null").
				SetCode(k.code).
				Add()
		}
		return
	}
	ord, ordered := compareValues(rv, cv)
	if !ordered {
		if !k.equality {
			ctx.unexpected(k.name, "a value comparable with "+cv.Type().String()+" (numbers, strings or times on both sides)", typeName(cv), value)
			return
		}
		ord = ordUnordered
		if reflect.DeepEqual(rv.Interface(), cv.Interface()) {
			ord = ordEqual
		}
	}
	if k.accept(ord) {
		return
	}
	ctx.BuildViolation(messageOr(message, k.message)).
		SetParameter("{{ value }}", FormatValue(value)).
		SetParameter("{{ compared_value }}", FormatValue(compared)).
		SetParameter("{{ compared_value_type }}", cv.Type().String()).
		SetCode(k.code).
		Add()
}

// EqualTo requires a value equal to Value. Numbers are compared by value
// whatever their kinds, strings by content, times with time.Time.Equal and
// anything else with reflect.DeepEqual. Null is ignored.
//
// Value may be read from the struct being validated, which replaces Symfony's
// propertyPath option: EqualTo{Value: s.Password}. A nil pointer Value is
// equal to nothing: the constraint fails, as it does in Symfony when the
// compared property is null.
//
// Symfony: Assert\EqualTo.
type EqualTo struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be equal to {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c EqualTo) Validate(value any, ctx *Context) {
	comparison{
		name:     "EqualTo",
		message:  "This value should be equal to {{ compared_value }}.",
		code:     CodeEqualToNotEqual,
		accept:   func(o ordering) bool { return o == ordEqual },
		equality: true,
	}.validate(ctx, value, c.Value, c.Message)
}

// NotEqualTo requires a value that is not equal to Value, with the equality
// of [EqualTo]. Null is ignored.
//
// Symfony: Assert\NotEqualTo.
type NotEqualTo struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should not be equal to {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c NotEqualTo) Validate(value any, ctx *Context) {
	comparison{
		name:     "NotEqualTo",
		message:  "This value should not be equal to {{ compared_value }}.",
		code:     CodeNotEqualToIsEqual,
		accept:   func(o ordering) bool { return o != ordEqual },
		equality: true,
	}.validate(ctx, value, c.Value, c.Message)
}

// identical reports whether a and b have the same type and the same value.
func identical(a, b reflect.Value) bool {
	if a.Type() != b.Type() {
		return false
	}
	if ta, ok := asTime(a); ok {
		tb, _ := asTime(b)
		return ta.Equal(tb)
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

func validateIdentity(ctx *Context, name string, value, compared any, want bool, message, code string) {
	if compared == nil {
		ctx.invalidDefinition(name, "Value must be set")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	cv, ok := indirectValue(compared)
	if !ok {
		// A nil pointer: a value is never identical to nothing.
		if want {
			ctx.BuildViolation(message).
				SetParameter("{{ value }}", FormatValue(value)).
				SetParameter("{{ compared_value }}", FormatValue(nil)).
				SetParameter("{{ compared_value_type }}", "null").
				SetCode(code).
				Add()
		}
		return
	}
	if identical(rv, cv) == want {
		return
	}
	ctx.BuildViolation(message).
		SetParameter("{{ value }}", FormatValue(value)).
		SetParameter("{{ compared_value }}", FormatValue(compared)).
		SetParameter("{{ compared_value_type }}", cv.Type().String()).
		SetCode(code).
		Add()
}

// IdenticalTo requires a value of the same type as Value and equal to it:
// unlike [EqualTo], int64(1) is not identical to 1. Pointers are dereferenced
// on both sides and null is ignored.
//
// Symfony: Assert\IdenticalTo.
type IdenticalTo struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be identical to
	// {{ compared_value_type }} {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c IdenticalTo) Validate(value any, ctx *Context) {
	validateIdentity(ctx, "IdenticalTo", value, c.Value, true,
		messageOr(c.Message, "This value should be identical to {{ compared_value_type }} {{ compared_value }}."),
		CodeIdenticalToNotIdentical)
}

// NotIdenticalTo requires a value that is not identical to Value, see
// [IdenticalTo]. Null is ignored.
//
// Symfony: Assert\NotIdenticalTo.
type NotIdenticalTo struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should not be identical to
	// {{ compared_value_type }} {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c NotIdenticalTo) Validate(value any, ctx *Context) {
	validateIdentity(ctx, "NotIdenticalTo", value, c.Value, false,
		messageOr(c.Message, "This value should not be identical to {{ compared_value_type }} {{ compared_value }}."),
		CodeNotIdenticalToIsIdentical)
}

// GreaterThan requires a value greater than Value. It compares numbers of any
// integer or float kind, strings and time.Time values; any other pairing is
// reported as a *[UnexpectedTypeError]. Null is ignored, and a nil pointer
// Value disables the constraint.
//
// Symfony: Assert\GreaterThan.
type GreaterThan struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be greater than {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c GreaterThan) Validate(value any, ctx *Context) {
	comparison{
		name:    "GreaterThan",
		message: "This value should be greater than {{ compared_value }}.",
		code:    CodeGreaterThanTooLow,
		accept:  func(o ordering) bool { return o == ordGreater },
	}.validate(ctx, value, c.Value, c.Message)
}

// GreaterThanOrEqual requires a value greater than or equal to Value, see
// [GreaterThan].
//
// Symfony: Assert\GreaterThanOrEqual.
type GreaterThanOrEqual struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be greater than or equal to
	// {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c GreaterThanOrEqual) Validate(value any, ctx *Context) {
	comparison{
		name:    "GreaterThanOrEqual",
		message: "This value should be greater than or equal to {{ compared_value }}.",
		code:    CodeGreaterThanOrEqualTooLow,
		accept:  func(o ordering) bool { return o == ordGreater || o == ordEqual },
	}.validate(ctx, value, c.Value, c.Message)
}

// LessThan requires a value less than Value, see [GreaterThan].
//
// Symfony: Assert\LessThan.
type LessThan struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be less than {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c LessThan) Validate(value any, ctx *Context) {
	comparison{
		name:    "LessThan",
		message: "This value should be less than {{ compared_value }}.",
		code:    CodeLessThanTooHigh,
		accept:  func(o ordering) bool { return o == ordLess },
	}.validate(ctx, value, c.Value, c.Message)
}

// LessThanOrEqual requires a value less than or equal to Value, see
// [GreaterThan].
//
// Symfony: Assert\LessThanOrEqual.
type LessThanOrEqual struct {
	// Value is the value to compare with.
	Value any
	// Message overrides "This value should be less than or equal to
	// {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c LessThanOrEqual) Validate(value any, ctx *Context) {
	comparison{
		name:    "LessThanOrEqual",
		message: "This value should be less than or equal to {{ compared_value }}.",
		code:    CodeLessThanOrEqualTooHigh,
		accept:  func(o ordering) bool { return o == ordLess || o == ordEqual },
	}.validate(ctx, value, c.Value, c.Message)
}

// Positive requires a number greater than zero. Null is ignored.
//
// Symfony: Assert\Positive.
type Positive struct {
	// Message overrides "This value should be positive.".
	Message string
}

// Validate implements [Constraint].
func (c Positive) Validate(value any, ctx *Context) {
	comparison{
		name:    "Positive",
		message: "This value should be positive.",
		code:    CodeGreaterThanTooLow,
		accept:  func(o ordering) bool { return o == ordGreater },
	}.validate(ctx, value, 0, c.Message)
}

// PositiveOrZero requires a number greater than or equal to zero. Null is
// ignored.
//
// Symfony: Assert\PositiveOrZero.
type PositiveOrZero struct {
	// Message overrides "This value should be either positive or zero.".
	Message string
}

// Validate implements [Constraint].
func (c PositiveOrZero) Validate(value any, ctx *Context) {
	comparison{
		name:    "PositiveOrZero",
		message: "This value should be either positive or zero.",
		code:    CodeGreaterThanOrEqualTooLow,
		accept:  func(o ordering) bool { return o == ordGreater || o == ordEqual },
	}.validate(ctx, value, 0, c.Message)
}

// Negative requires a number less than zero. Null is ignored.
//
// Symfony: Assert\Negative.
type Negative struct {
	// Message overrides "This value should be negative.".
	Message string
}

// Validate implements [Constraint].
func (c Negative) Validate(value any, ctx *Context) {
	comparison{
		name:    "Negative",
		message: "This value should be negative.",
		code:    CodeLessThanTooHigh,
		accept:  func(o ordering) bool { return o == ordLess },
	}.validate(ctx, value, 0, c.Message)
}

// NegativeOrZero requires a number less than or equal to zero. Null is
// ignored.
//
// Symfony: Assert\NegativeOrZero.
type NegativeOrZero struct {
	// Message overrides "This value should be either negative or zero.".
	Message string
}

// Validate implements [Constraint].
func (c NegativeOrZero) Validate(value any, ctx *Context) {
	comparison{
		name:    "NegativeOrZero",
		message: "This value should be either negative or zero.",
		code:    CodeLessThanOrEqualTooHigh,
		accept:  func(o ordering) bool { return o == ordLess || o == ordEqual },
	}.validate(ctx, value, 0, c.Message)
}

// DivisibleBy requires a number that is a multiple of Value. Floats tolerate
// the rounding error of decimal fractions, so that 0.3 is a multiple of 0.1.
// Null is ignored.
//
// Symfony: Assert\DivisibleBy.
type DivisibleBy struct {
	// Value is the divisor, a non-zero number.
	Value any
	// Message overrides "This value should be a multiple of {{ compared_value }}.".
	Message string
}

// Validate implements [Constraint].
func (c DivisibleBy) Validate(value any, ctx *Context) {
	if c.Value == nil {
		ctx.invalidDefinition("DivisibleBy", "Value must be set")
		return
	}
	dv, ok := indirectValue(c.Value)
	if !ok {
		return
	}
	divisor, ok := numberOf(dv)
	if !ok || divisor.isNaN() || divisor.isZero() {
		ctx.invalidDefinition("DivisibleBy", "Value must be a non-zero number")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	n, ok := numberOf(rv)
	if !ok {
		ctx.unexpected("DivisibleBy", "a number", "numeric", value)
		return
	}
	if divisible(n, divisor) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be a multiple of {{ compared_value }}.")).
		SetParameter("{{ value }}", FormatValue(value)).
		SetParameter("{{ compared_value }}", FormatValue(c.Value)).
		SetParameter("{{ compared_value_type }}", dv.Type().String()).
		SetCode(CodeDivisibleByNotDivisible).
		Add()
}

// Range requires a value between Min and Max, both included. It compares
// numbers of any integer or float kind, strings and time.Time values. Null
// is ignored.
//
// A nil bound is not checked, so the zero value of a bound means "no bound"
// while 0 is a real bound: Range{Min: 0} requires a non-negative number.
// Bounds may be given as values or as pointers, which are dereferenced:
// Range{Min: 18}, Range{Min: validator.Num(18)} and Range{Min: s.MinAge} are
// equivalent. At least one bound must be set.
//
// A string checked against numeric bounds is reported with InvalidMessage;
// any other pairing that cannot be ordered is a *[UnexpectedTypeError].
//
// Symfony: Assert\Range.
type Range struct {
	// Min is the lower bound, or nil for none.
	Min any
	// Max is the upper bound, or nil for none.
	Max any
	// NotInRangeMessage overrides "This value should be between {{ min }} and
	// {{ max }}.", used when both bounds are set.
	NotInRangeMessage string
	// MinMessage overrides "This value should be {{ limit }} or more.", used
	// when only Min is set.
	MinMessage string
	// MaxMessage overrides "This value should be {{ limit }} or less.", used
	// when only Max is set.
	MaxMessage string
	// InvalidMessage overrides "This value should be a valid number.".
	InvalidMessage string
}

// Validate implements [Constraint].
func (c Range) Validate(value any, ctx *Context) {
	if c.Min == nil && c.Max == nil {
		ctx.invalidDefinition("Range", "either Min or Max must be set")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	lower, hasMin := indirectValue(c.Min)
	upper, hasMax := indirectValue(c.Max)

	var below, above bool
	if hasMin {
		ord, ordered := compareValues(rv, lower)
		if !ordered {
			c.incomparable(ctx, value, rv, lower)
			return
		}
		below = ord == ordLess || ord == ordUnordered
	}
	if hasMax {
		ord, ordered := compareValues(rv, upper)
		if !ordered {
			c.incomparable(ctx, value, rv, upper)
			return
		}
		above = ord == ordGreater || ord == ordUnordered
	}

	switch {
	case hasMin && hasMax && (below || above):
		ctx.BuildViolation(messageOr(c.NotInRangeMessage, "This value should be between {{ min }} and {{ max }}.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetParameter("{{ min }}", FormatValue(c.Min)).
			SetParameter("{{ max }}", FormatValue(c.Max)).
			SetCode(CodeRangeNotInRange).
			Add()
	case above:
		ctx.BuildViolation(messageOr(c.MaxMessage, "This value should be {{ limit }} or less.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetParameter("{{ limit }}", FormatValue(c.Max)).
			SetCode(CodeRangeTooHigh).
			Add()
	case below:
		ctx.BuildViolation(messageOr(c.MinMessage, "This value should be {{ limit }} or more.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetParameter("{{ limit }}", FormatValue(c.Min)).
			SetCode(CodeRangeTooLow).
			Add()
	}
}

// incomparable reports a value that cannot be ordered against a bound.
func (c Range) incomparable(ctx *Context, value any, rv, bound reflect.Value) {
	if _, numeric := numberOf(bound); numeric && rv.Kind() == reflect.String {
		ctx.BuildViolation(messageOr(c.InvalidMessage, "This value should be a valid number.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetCode(CodeRangeInvalidCharacters).
			Add()
		return
	}
	ctx.unexpected("Range", "a value comparable with "+bound.Type().String()+" (numbers, strings or times on both sides)", typeName(bound), value)
}

// typeName names the type of the values comparable with v, in the
// vocabulary of the "This value should be of type {{ type }}." violation.
func typeName(v reflect.Value) string {
	if _, isTime := asTime(v); isTime {
		return "datetime"
	}
	if _, isNumber := numberOf(v); isNumber {
		return "numeric"
	}
	if v.Kind() == reflect.String {
		return "string"
	}
	return v.Type().String()
}
