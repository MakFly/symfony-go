package validator_test

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"testing"
	"time"
	"unsafe"

	"github.com/MakFly/symfony-go/validator"
)

// TestNoPanicOnAnyValue applies every built-in constraint to values of every
// shape. A constraint may report a violation or a usage error, never panic.
func TestNoPanicOnAnyValue(t *testing.T) {
	type private struct {
		hidden *int
		fn     func()
	}
	var (
		nilAny     any
		nilPointer *string
		nilFunc    func()
		nilChan    chan int
		nilMap     map[string]any
		nilSlice   []any
		nilError   error
		number     = 3
		selfRef    any
	)
	selfRef = &selfRef
	nested := any(&nilPointer)

	values := []any{
		nil, nilAny, nilPointer, nilFunc, nilChan, nilMap, nilSlice, nilError, &nilAny, nested, selfRef,
		true, false, 0, -1, int8(math.MinInt8), int64(math.MinInt64), uint(0), uint64(math.MaxUint64), uintptr(1),
		float32(1.5), 0.0, math.NaN(), math.Inf(1), math.Inf(-1), complex(1, 2), complex64(0),
		"", "a", "\xff\xfe", "2026-01-01", "user@example.com", "http://example.com", status("draft"), []byte(nil), []byte("{}"),
		&number, ptr(ptr(ptr("deep"))), ptr(""),
		[]int{}, []int{1, 1}, []string{"a", ""}, []any{nil, 1, "a", []int{1}, map[string]int{}, func() {}, nilPointer},
		[0]int{}, [2]string{"a", "a"}, [][]any{{nil}, nil},
		map[string]int{}, map[any]any{1: "a", "b": nil, 2.5: []int{}, true: struct{}{}}, map[string][]string{"k": nil},
		struct{}{}, private{}, &private{fn: func() {}}, time.Time{}, time.Now(), ptr(time.Now()), time.Second,
		make(chan int), func() {}, unsafe.Pointer(&number), fmt.Errorf("an error"), label{"stringer"}, &pointerLabel{"stringer"},
		signUp{}, &signUp{}, []*signUp{nil, {}}, map[string]signUp{"k": {}}, &node{Children: []*node{nil}},
	}

	inner := []validator.Constraint{validator.NotBlank{}, validator.Length{Min: 2}, validator.Positive{}}
	constraints := []validator.Constraint{
		validator.NotBlank{}, validator.NotBlank{AllowNil: true, Normalizer: func(s string) string { return s }},
		validator.Blank{}, validator.NotNull{}, validator.IsNull{}, validator.IsTrue{}, validator.IsFalse{},
		validator.Type{Types: []string{"int", "numeric", "digit", "list", "time.Time", "finite-number"}},
		validator.Length{Min: 1, Max: 3}, validator.Length{Exactly: 2, CountUnit: validator.CountBytes},
		validator.Email{}, validator.Email{Mode: validator.EmailHTML5AllowNoTLD},
		validator.URL{}, validator.URL{Protocols: []string{"*"}, RelativeProtocol: true, RequireTLD: true},
		validator.Regex{Pattern: regexp.MustCompile(`a`)}, validator.Regex{Pattern: `^$`, NotMatch: true},
		validator.UUID{}, validator.UUID{Versions: []int{4}},
		validator.IP{}, validator.IP{Version: validator.IPAll}, validator.Hostname{}, validator.Hostname{AllowNoTLD: true}, validator.JSON{},
		validator.EqualTo{Value: 1}, validator.EqualTo{Value: "a"}, validator.EqualTo{Value: []int{1}}, validator.EqualTo{Value: math.NaN()},
		validator.NotEqualTo{Value: nilPointer}, validator.NotEqualTo{Value: struct{}{}},
		validator.IdenticalTo{Value: 1}, validator.NotIdenticalTo{Value: time.Time{}},
		validator.GreaterThan{Value: 1}, validator.GreaterThanOrEqual{Value: "a"}, validator.LessThan{Value: time.Now()},
		validator.LessThanOrEqual{Value: 1.5}, validator.GreaterThan{Value: uint64(math.MaxUint64)}, validator.LessThan{Value: math.Inf(1)},
		validator.Positive{}, validator.PositiveOrZero{}, validator.Negative{}, validator.NegativeOrZero{},
		validator.DivisibleBy{Value: 2}, validator.DivisibleBy{Value: 0.1}, validator.DivisibleBy{Value: math.Inf(1)},
		validator.Range{Min: 1, Max: 2}, validator.Range{Min: "a"}, validator.Range{Max: time.Now()}, validator.Range{Min: validator.Num(0.5)},
		validator.Choice{Choices: []any{nil, 1, "a", 2.5, []int{1}, nilPointer}},
		validator.Choice{Choices: validator.Choices("a", "b"), Multiple: true, Min: 1, Max: 2},
		validator.Count{Min: 1, Max: 2}, validator.Count{Exactly: 1, DivisibleBy: 2},
		validator.Unique{}, validator.Unique{Normalizer: func(v any) any { return fmt.Sprint(v) }},
		validator.Date{}, validator.DateTime{Layout: time.RFC3339}, validator.Time{},
		validator.All{Constraints: inner}, validator.All{}, validator.Valid{},
		validator.AtLeastOneOf{Constraints: inner}, validator.Sequentially{Constraints: inner},
		validator.Callback{Func: func(ctx *validator.Context) { ctx.Validate(ctx.Value(), "[x]", inner...) }},
		validator.When{Expression: func(ctx *validator.Context) bool { return ctx.Value() != nil }, Constraints: inner, Otherwise: inner},
		// Misconfigured constraints must fail, not panic.
		validator.Length{}, validator.Count{}, validator.Range{}, validator.Regex{}, validator.Choice{}, validator.Type{},
		validator.GreaterThan{}, validator.DivisibleBy{}, validator.AtLeastOneOf{}, validator.Callback{}, validator.When{},
	}

	v := validator.New()
	for i, value := range values {
		for _, constraint := range constraints {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("value #%d (%T) with %#v panicked: %v", i, value, constraint, r)
					}
				}()
				violations, err := v.Validate(context.Background(), value, constraint)
				if err != nil && violations != nil {
					t.Errorf("value #%d (%T) with %T returned both violations and the error %v", i, value, constraint, err)
				}
				for _, violation := range violations {
					if violation.Message == "" {
						t.Errorf("value #%d (%T) with %T reported a violation without a message", i, value, constraint)
					}
					_ = violation.String()
				}
			}()
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("value #%d (%T) without constraints panicked: %v", i, value, r)
				}
			}()
			_, _ = v.Validate(context.Background(), value)
			_ = validator.FormatValue(value)
			_ = validator.Indirect(value)
		}()
	}
}
