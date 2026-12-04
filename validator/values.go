package validator

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxIndirections bounds pointer chasing, so that a pointer that refers to
// itself cannot loop forever.
const maxIndirections = 32

var timeType = reflect.TypeFor[time.Time]()

// Indirect dereferences pointers and interfaces and returns the underlying
// value. It returns nil for an untyped nil and for a nil pointer or interface,
// which the built-in constraints treat as null. Custom constraints use it to
// accept both T and *T:
//
//	s, ok := validator.Indirect(value).(string)
func Indirect(value any) any {
	rv, ok := indirectValue(value)
	if !ok {
		return nil
	}
	return rv.Interface()
}

// indirectValue dereferences value. ok is false when value is null.
func indirectValue(value any) (rv reflect.Value, ok bool) {
	if value == nil {
		return reflect.Value{}, false
	}
	rv = reflect.ValueOf(value)
	for hops := 0; rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface; hops++ {
		if rv.IsNil() || hops >= maxIndirections {
			return reflect.Value{}, false
		}
		rv = rv.Elem()
	}
	return rv, true
}

// isNull reports whether value is null for NotNull, IsNull and NotBlank: a nil
// pointer, interface, slice, map, func or channel.
func isNull(value any) bool {
	rv, ok := indirectValue(value)
	if !ok {
		return true
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

func cascadable(kind reflect.Kind) bool {
	switch kind {
	case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
		return true
	}
	return false
}

// stringValue extracts the string validated by a string constraint: a string
// kind, a fmt.Stringer or a []byte. A named byte slice with a String method,
// such as net.IP, is read through that method; any other byte slice is read
// as raw text. null is true for a null value; ok is false when value is none
// of them. err reports a String method that panicked.
func stringValue(value any) (s string, null, ok bool, err error) {
	if value == nil {
		return "", true, false, nil
	}
	rv := reflect.ValueOf(value)
	var stringer fmt.Stringer
	for hops := 0; rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface; hops++ {
		if rv.IsNil() || hops >= maxIndirections {
			return "", true, false, nil
		}
		if st, isStringer := rv.Interface().(fmt.Stringer); isStringer && stringer == nil {
			// Remember methods declared on the pointer receiver.
			stringer = st
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.String {
		return rv.String(), false, true, nil
	}
	if st, isStringer := rv.Interface().(fmt.Stringer); isStringer {
		stringer = st
	}
	if stringer != nil {
		s, err := callString(stringer)
		return s, false, err == nil, err
	}
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		return string(rv.Bytes()), false, true, nil
	}
	return "", false, false, nil
}

// callString calls the String method of st, which is user code run on input
// data: a method promoted from a nil embedded pointer, for example, panics.
// The panic is turned into an error so that it cannot crash the validation.
func callString(st fmt.Stringer) (s string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the String method of %T panicked: %v", st, r)
		}
	}()
	return st.String(), nil
}

// FormatValue returns the representation of value used for the "{{ value }}"
// parameter of violation messages: strings are wrapped in double quotes, nil
// is "null", booleans are "true" and "false", numbers are printed as is, times
// as "2006-01-02 15:04:05", collections as "array" and other values with
// their String method, or "object" without one or when it panics.
//
// Symfony: ConstraintValidator::formatValue().
func FormatValue(value any) string {
	rv, ok := indirectValue(value)
	if !ok {
		return "null"
	}
	if t, isTime := asTime(rv); isTime {
		return t.Format(time.DateTime)
	}
	if rv.Kind() == reflect.String {
		return `"` + rv.String() + `"`
	}
	// A String method that panics falls back to the description of the kind:
	// rendering a violation message must not crash the validation.
	if st, isStringer := value.(fmt.Stringer); isStringer {
		if s, err := callString(st); err == nil {
			return s
		}
	} else if st, isStringer := rv.Interface().(fmt.Stringer); isStringer {
		if s, err := callString(st); err == nil {
			return s
		}
	}
	switch rv.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10)
	case reflect.Float32:
		return formatFloat(rv.Float(), 32)
	case reflect.Float64:
		return formatFloat(rv.Float(), 64)
	case reflect.Slice, reflect.Map:
		if rv.IsNil() {
			return "null"
		}
		return "array"
	case reflect.Array:
		return "array"
	}
	return "object"
}

func formatFloat(f float64, bits int) string {
	switch {
	case math.IsNaN(f):
		return "NAN"
	case math.IsInf(f, 1):
		return "INF"
	case math.IsInf(f, -1):
		return "-INF"
	}
	if abs := math.Abs(f); abs != 0 && (abs >= 1e21 || abs < 1e-6) {
		return strconv.FormatFloat(f, 'g', -1, bits)
	}
	return strconv.FormatFloat(f, 'f', -1, bits)
}

func formatValues(values []any) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = FormatValue(v)
	}
	return strings.Join(parts, ", ")
}

// asTime returns rv as a time.Time when it is one, or a type defined from it.
func asTime(rv reflect.Value) (time.Time, bool) {
	if rv.Kind() != reflect.Struct || !rv.Type().ConvertibleTo(timeType) {
		return time.Time{}, false
	}
	t, ok := rv.Convert(timeType).Interface().(time.Time)
	return t, ok
}

// ordering is the result of comparing two values.
type ordering int

const (
	ordLess ordering = iota - 1
	ordEqual
	ordGreater
	// ordUnordered is the result of a comparison with NaN.
	ordUnordered
)

func orderingOf(cmp int) ordering {
	switch {
	case cmp < 0:
		return ordLess
	case cmp > 0:
		return ordGreater
	}
	return ordEqual
}

// compareValues orders a and b. ok is false when they are not of comparable
// types: both numbers (of any integer or float kind), both strings or both
// times.
func compareValues(a, b reflect.Value) (ord ordering, ok bool) {
	if ta, isTime := asTime(a); isTime {
		tb, isTime := asTime(b)
		if !isTime {
			return 0, false
		}
		return orderingOf(ta.Compare(tb)), true
	}
	if na, isNumber := numberOf(a); isNumber {
		nb, isNumber := numberOf(b)
		if !isNumber {
			return 0, false
		}
		return compareNumbers(na, nb), true
	}
	if a.Kind() == reflect.String && b.Kind() == reflect.String {
		return orderingOf(strings.Compare(a.String(), b.String())), true
	}
	return 0, false
}

// looseEqual reports whether a and b are equal: by value across numeric
// kinds and named types when they are comparable, by reflect.DeepEqual
// otherwise.
func looseEqual(a, b reflect.Value) bool {
	if ord, ok := compareValues(a, b); ok {
		return ord == ordEqual
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

type numberKind int

const (
	numberInt numberKind = iota
	numberUint
	numberFloat
)

// number is a numeric value of any Go integer or float kind.
type number struct {
	kind numberKind
	i    int64
	u    uint64
	f    float64
}

func numberOf(rv reflect.Value) (number, bool) {
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return number{kind: numberInt, i: rv.Int()}, true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return number{kind: numberUint, u: rv.Uint()}, true
	case reflect.Float32, reflect.Float64:
		return number{kind: numberFloat, f: rv.Float()}, true
	}
	return number{}, false
}

func (n number) isNaN() bool { return n.kind == numberFloat && math.IsNaN(n.f) }

func (n number) isZero() bool {
	switch n.kind {
	case numberInt:
		return n.i == 0
	case numberUint:
		return n.u == 0
	}
	return n.f == 0
}

func (n number) float() float64 {
	switch n.kind {
	case numberInt:
		return float64(n.i)
	case numberUint:
		return float64(n.u)
	}
	return n.f
}

// magnitude returns the absolute value of an integer number.
func (n number) magnitude() uint64 {
	if n.kind == numberUint {
		return n.u
	}
	if n.i < 0 {
		return uint64(-(n.i + 1)) + 1
	}
	return uint64(n.i)
}

// big returns n as an exact arbitrary-precision float. n must not be NaN.
func (n number) big() *big.Float {
	switch n.kind {
	case numberInt:
		return new(big.Float).SetInt64(n.i)
	case numberUint:
		return new(big.Float).SetUint64(n.u)
	}
	return new(big.Float).SetFloat64(n.f)
}

// compareNumbers orders x and y exactly, whatever their kinds: an int64 is
// never rounded to a float64 to be compared.
func compareNumbers(x, y number) ordering {
	if x.isNaN() || y.isNaN() {
		return ordUnordered
	}
	switch {
	case x.kind == numberInt && y.kind == numberInt:
		return orderingOf(compareOrdered(x.i, y.i))
	case x.kind == numberUint && y.kind == numberUint:
		return orderingOf(compareOrdered(x.u, y.u))
	case x.kind == numberFloat && y.kind == numberFloat:
		return orderingOf(compareOrdered(x.f, y.f))
	case x.kind == numberInt && y.kind == numberUint:
		if x.i < 0 {
			return ordLess
		}
		return orderingOf(compareOrdered(uint64(x.i), y.u))
	case x.kind == numberUint && y.kind == numberInt:
		if y.i < 0 {
			return ordGreater
		}
		return orderingOf(compareOrdered(x.u, uint64(y.i)))
	}
	return orderingOf(x.big().Cmp(y.big()))
}

func compareOrdered[T int64 | uint64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// divisible reports whether x is a multiple of y. y must not be zero.
func divisible(x, y number) bool {
	if x.kind != numberFloat && y.kind != numberFloat {
		return x.magnitude()%y.magnitude() == 0
	}
	xf, yf := x.float(), y.float()
	if math.IsNaN(xf) || math.IsNaN(yf) || math.IsInf(xf, 0) || math.IsInf(yf, 0) {
		return false
	}
	if math.Mod(xf, yf) == 0 {
		return true
	}
	if y.kind != numberFloat {
		return false
	}
	// Symfony: tolerate the rounding error of decimal fractions, so that 0.3
	// is a multiple of 0.1. Only a float divisor can be such a fraction.
	quotient := xf / yf
	return fmt.Sprintf("%.12e", quotient) == fmt.Sprintf("%.12e", math.Round(quotient))
}

// mapEntry is a key of a map and its value.
type mapEntry struct{ key, value reflect.Value }

// sortedEntries returns the entries of the map rv in a stable order of keys.
// The values are read while iterating: a NaN key cannot be looked up again.
func sortedEntries(rv reflect.Value) []mapEntry {
	entries := make([]mapEntry, 0, rv.Len())
	for iter := rv.MapRange(); iter.Next(); {
		entries = append(entries, mapEntry{key: iter.Key(), value: iter.Value()})
	}
	slices.SortFunc(entries, func(x, y mapEntry) int {
		a, b := x.key, y.key
		ua, ub := a, b
		for ua.Kind() == reflect.Interface && !ua.IsNil() {
			ua = ua.Elem()
		}
		for ub.Kind() == reflect.Interface && !ub.IsNil() {
			ub = ub.Elem()
		}
		if ord, ok := compareValues(ua, ub); ok && ord != ordUnordered {
			return int(ord)
		}
		return strings.Compare(fmt.Sprint(a.Interface()), fmt.Sprint(b.Interface()))
	})
	return entries
}
