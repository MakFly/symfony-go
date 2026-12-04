package validator

import (
	"hash/maphash"
	"math"
	"reflect"
	"slices"
	"strconv"
)

// Choices converts a list of values of one type into the []any expected by
// [Choice]:
//
//	validator.Choice{Choices: validator.Choices("draft", "published")}
func Choices[T any](values ...T) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// Choice requires a value that is one of Choices. Values are matched with the
// equality of [EqualTo]: a named string type matches a string choice and
// numbers match across kinds. Null is ignored.
//
// With Multiple, the value is a slice or array whose elements must all be
// valid choices, and Min and Max bound the number of selected elements.
//
// Symfony: Assert\Choice.
type Choice struct {
	// Choices lists the accepted values.
	Choices []any
	// Callback returns the accepted values when Choices is nil. Symfony:
	// callback.
	Callback func() []any
	// Multiple validates every element of a slice or array.
	Multiple bool
	// Min is the minimum number of selected elements with Multiple. Zero
	// means no minimum.
	Min int
	// Max is the maximum number of selected elements with Multiple. Zero
	// means no maximum.
	Max int
	// Message overrides "The value you selected is not a valid choice.".
	Message string
	// MultipleMessage overrides "One or more of the given values is invalid.".
	MultipleMessage string
	// MinMessage overrides the message used when too few elements are selected.
	MinMessage string
	// MaxMessage overrides the message used when too many elements are selected.
	MaxMessage string
}

// Validate implements [Constraint].
func (c Choice) Validate(value any, ctx *Context) {
	choices := c.Choices
	if choices == nil && c.Callback != nil {
		choices = c.Callback()
	}
	switch {
	case c.Choices == nil && c.Callback == nil:
		ctx.invalidDefinition("Choice", "either Choices or Callback must be set")
		return
	case c.Min < 0 || c.Max < 0 || c.Max != 0 && c.Max < c.Min:
		ctx.invalidDefinition("Choice", "Min and Max cannot be negative, and Max cannot be lower than Min")
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	allowed := func(v reflect.Value) bool {
		candidate, ok := indirectValue(v.Interface())
		for _, choice := range choices {
			cv, choiceOK := indirectValue(choice)
			if ok != choiceOK {
				continue
			}
			if !ok || looseEqual(candidate, cv) {
				return true
			}
		}
		return false
	}

	if !c.Multiple {
		if allowed(rv) {
			return
		}
		ctx.BuildViolation(messageOr(c.Message, "The value you selected is not a valid choice.")).
			SetParameter("{{ value }}", FormatValue(value)).
			SetParameter("{{ choices }}", formatValues(choices)).
			SetCode(CodeChoiceNoSuchChoice).
			Add()
		return
	}

	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		ctx.unexpected("Choice", "a slice or an array when Multiple is set", "array", value)
		return
	}
	for i := range rv.Len() {
		if element := rv.Index(i); !allowed(element) {
			ctx.BuildViolation(messageOr(c.MultipleMessage, "One or more of the given values is invalid.")).
				SetParameter("{{ value }}", FormatValue(element.Interface())).
				SetParameter("{{ choices }}", formatValues(choices)).
				SetCode(CodeChoiceNoSuchChoice).
				SetInvalidValue(element.Interface()).
				Add()
			return
		}
	}
	switch count := rv.Len(); {
	case count < c.Min:
		ctx.BuildViolation(messageOr(c.MinMessage, "You must select at least {{ limit }} choice.|You must select at least {{ limit }} choices.")).
			SetParameter("{{ limit }}", strconv.Itoa(c.Min)).
			SetPlural(c.Min).
			SetCode(CodeChoiceTooFew).
			Add()
	case c.Max != 0 && count > c.Max:
		ctx.BuildViolation(messageOr(c.MaxMessage, "You must select at most {{ limit }} choice.|You must select at most {{ limit }} choices.")).
			SetParameter("{{ limit }}", strconv.Itoa(c.Max)).
			SetPlural(c.Max).
			SetCode(CodeChoiceTooMany).
			Add()
	}
}

// Count requires a slice, array or map whose number of elements is between
// Min and Max. A nil pointer is ignored; a nil slice or map has zero
// elements.
//
// A bound left at zero is not checked, and at least one of Min, Max, Exactly
// and DivisibleBy must be set.
//
// Symfony: Assert\Count.
type Count struct {
	// Min is the minimum number of elements. Zero means no minimum.
	Min int
	// Max is the maximum number of elements. Zero means no maximum.
	Max int
	// Exactly is a shortcut for Min and Max set to the same value.
	Exactly int
	// DivisibleBy requires the number of elements to be a multiple of it.
	// Zero disables the check.
	DivisibleBy int
	// MinMessage overrides the message used when there are too few elements.
	MinMessage string
	// MaxMessage overrides the message used when there are too many elements.
	MaxMessage string
	// ExactMessage overrides the message used when Min equals Max.
	ExactMessage string
	// DivisibleByMessage overrides "The number of elements in this collection
	// should be a multiple of {{ compared_value }}.".
	DivisibleByMessage string
}

// Validate implements [Constraint].
func (c Count) Validate(value any, ctx *Context) {
	lower, upper, reason := bounds(c.Min, c.Max, c.Exactly)
	switch {
	case reason != "":
	case c.DivisibleBy < 0:
		reason = "DivisibleBy cannot be negative"
	case lower == 0 && upper == 0 && c.DivisibleBy == 0:
		reason = "either Min, Max, Exactly or DivisibleBy must be set"
	}
	if reason != "" {
		ctx.invalidDefinition("Count", reason)
		return
	}
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
	default:
		ctx.unexpected("Count", "a slice, an array or a map", "array", value)
		return
	}
	count := rv.Len()

	var message, code string
	var limit int
	switch {
	case upper != 0 && count > upper:
		limit, code = upper, CodeCountTooMany
		message = messageOr(c.MaxMessage, "This collection should contain {{ limit }} element or less.|This collection should contain {{ limit }} elements or less.")
	case count < lower:
		limit, code = lower, CodeCountTooFew
		message = messageOr(c.MinMessage, "This collection should contain {{ limit }} element or more.|This collection should contain {{ limit }} elements or more.")
	case c.DivisibleBy != 0 && count%c.DivisibleBy != 0:
		ctx.BuildViolation(messageOr(c.DivisibleByMessage, "The number of elements in this collection should be a multiple of {{ compared_value }}.")).
			SetParameter("{{ value }}", strconv.Itoa(count)).
			SetParameter("{{ compared_value }}", strconv.Itoa(c.DivisibleBy)).
			SetParameter("{{ compared_value_type }}", "int").
			SetCode(CodeCountNotDivisibleBy).
			Add()
		return
	default:
		return
	}
	if lower == upper {
		code = CodeCountNotEqual
		message = messageOr(c.ExactMessage, "This collection should contain exactly {{ limit }} element.|This collection should contain exactly {{ limit }} elements.")
	}
	ctx.BuildViolation(message).
		SetParameter("{{ count }}", strconv.Itoa(count)).
		SetParameter("{{ limit }}", strconv.Itoa(limit)).
		SetPlural(limit).
		SetCode(code).
		Add()
}

// Unique requires a slice or array without duplicate elements. Elements are
// compared strictly, type included, and the first duplicate is reported. Null
// is ignored. Pointers are followed, in the elements and inside them: two
// pointers to equal values are duplicates.
//
// Symfony: Assert\Unique.
type Unique struct {
	// Message overrides "This collection should contain only unique elements.".
	Message string
	// Normalizer is applied to every element before the comparison, for
	// example to compare strings case-insensitively.
	Normalizer func(any) any
}

// Validate implements [Constraint].
func (c Unique) Validate(value any, ctx *Context) {
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		ctx.unexpected("Unique", "a slice or an array", "array", value)
		return
	}
	seen := make(map[any]struct{}, rv.Len())
	// The other elements are grouped by deepHash, so that each one is only
	// compared with the few that may equal it. The ones deepHash gives up on
	// are compared with all the others.
	var unhashable, unhashed []any
	buckets := make(map[uint64][]any)
	for i := range rv.Len() {
		element := rv.Index(i).Interface()
		if c.Normalizer != nil {
			element = c.Normalizer(element)
		}
		duplicate := false
		if element == nil || plain(reflect.TypeOf(element)) {
			_, duplicate = seen[element]
			seen[element] = struct{}{}
		} else {
			equalsAny := func(others []any) bool {
				return slices.ContainsFunc(others, func(other any) bool { return reflect.DeepEqual(element, other) })
			}
			budget := deepHashBudget
			if hash := deepHash(reflect.ValueOf(element), &budget); budget < 0 {
				duplicate = equalsAny(unhashable)
				unhashed = append(unhashed, element)
			} else {
				duplicate = equalsAny(buckets[hash]) || equalsAny(unhashed)
				buckets[hash] = append(buckets[hash], element)
			}
			unhashable = append(unhashable, element)
		}
		if duplicate {
			ctx.BuildViolation(messageOr(c.Message, "This collection should contain only unique elements.")).
				SetParameter("{{ value }}", FormatValue(element)).
				SetCode(CodeUniqueIsNotUnique).
				Add()
			return
		}
	}
}

// plain reports whether == and reflect.DeepEqual agree on the values of type
// t, which can then be map keys: t holds no pointer or interface, that == would
// compare by identity, and no slice, map or func, that it cannot compare.
func plain(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return true
	case reflect.Array:
		return plain(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			if !plain(t.Field(i).Type) {
				return false
			}
		}
		return true
	}
	return false
}

// deepHashBudget bounds the number of nested values deepHash visits for one
// element. Only a huge element, or one that contains itself, exceeds it.
const deepHashBudget = 1 << 16

// deepHashSeed is random, so that elements cannot be crafted to collide.
var deepHashSeed = maphash.MakeSeed()

// deepHash returns a hash of v such that two values equal for
// reflect.DeepEqual have the same hash. Every value visited is taken from
// budget; once it is negative the hash is meaningless and must not be used.
func deepHash(v reflect.Value, budget *int) uint64 {
	var h maphash.Hash
	h.SetSeed(deepHashSeed)
	writeDeepHash(&h, v, budget)
	return h.Sum64()
}

func writeDeepHash(h *maphash.Hash, v reflect.Value, budget *int) {
	if *budget--; *budget < 0 || !v.IsValid() {
		return
	}
	h.WriteByte(byte(v.Kind()))
	number := func(n uint64) { maphash.WriteComparable(h, n) }
	float := func(f float64) {
		if f == 0 {
			f = 0 // -0 equals +0
		}
		number(math.Float64bits(f))
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			number(1)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		number(uint64(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		number(v.Uint())
	case reflect.Float32, reflect.Float64:
		float(v.Float())
	case reflect.Complex64, reflect.Complex128:
		float(real(v.Complex()))
		float(imag(v.Complex()))
	case reflect.String:
		number(uint64(v.Len()))
		h.WriteString(v.String())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			writeDeepHash(h, v.Elem(), budget)
		}
	case reflect.Slice, reflect.Array:
		number(uint64(v.Len()))
		for i := range v.Len() {
			writeDeepHash(h, v.Index(i), budget)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			writeDeepHash(h, v.Field(i), budget)
		}
	case reflect.Map:
		// The entries are summed, because they come in no particular order.
		var sum uint64
		for iter := v.MapRange(); iter.Next(); {
			var entry maphash.Hash
			entry.SetSeed(deepHashSeed)
			writeDeepHash(&entry, iter.Key(), budget)
			writeDeepHash(&entry, iter.Value(), budget)
			sum += entry.Sum64()
		}
		number(uint64(v.Len()))
		number(sum)
	}
	// Functions, channels and unsafe pointers are only equal to themselves:
	// their kind is enough.
}
