package validator_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/validator"
)

func TestNotBlank(t *testing.T) {
	blank := []string{validator.CodeNotBlankIsBlank}
	var nilAny any
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.NotBlank{}, want: blank, message: "This value should not be blank."},
		{name: "nil interface", value: nilAny, constraint: validator.NotBlank{}, want: blank},
		{name: "empty string", value: "", constraint: validator.NotBlank{}, want: blank},
		{name: "string", value: "a", constraint: validator.NotBlank{}},
		{name: "string zero", value: "0", constraint: validator.NotBlank{}},
		{name: "whitespace is not blank", value: " ", constraint: validator.NotBlank{}},
		{name: "whitespace with normalizer", value: " \t", constraint: validator.NotBlank{Normalizer: strings.TrimSpace}, want: blank},
		{name: "int zero", value: 0, constraint: validator.NotBlank{}},
		{name: "float zero", value: 0.0, constraint: validator.NotBlank{}},
		{name: "false", value: false, constraint: validator.NotBlank{}, want: blank},
		{name: "true", value: true, constraint: validator.NotBlank{}},
		{name: "nil slice", value: []string(nil), constraint: validator.NotBlank{}, want: blank},
		{name: "empty slice", value: []string{}, constraint: validator.NotBlank{}, want: blank},
		{name: "slice", value: []string{""}, constraint: validator.NotBlank{}},
		{name: "empty map", value: map[string]int{}, constraint: validator.NotBlank{}, want: blank},
		{name: "empty array", value: [0]int{}, constraint: validator.NotBlank{}, want: blank},
		{name: "nil pointer", value: (*string)(nil), constraint: validator.NotBlank{}, want: blank},
		{name: "pointer to empty string", value: ptr(""), constraint: validator.NotBlank{}, want: blank},
		{name: "pointer to string", value: ptr("a"), constraint: validator.NotBlank{}},
		{name: "pointer to pointer to empty string", value: ptr(ptr("")), constraint: validator.NotBlank{}, want: blank},
		{name: "zero struct", value: struct{}{}, constraint: validator.NotBlank{}},
		{name: "allow nil", value: nil, constraint: validator.NotBlank{AllowNil: true}},
		{name: "allow nil pointer", value: (*string)(nil), constraint: validator.NotBlank{AllowNil: true}},
		{name: "allow nil slice", value: []string(nil), constraint: validator.NotBlank{AllowNil: true}},
		{name: "allow nil still rejects empty string", value: "", constraint: validator.NotBlank{AllowNil: true}, want: blank},
		{name: "allow nil still rejects empty slice", value: []string{}, constraint: validator.NotBlank{AllowNil: true}, want: blank},
		{name: "custom message", value: "", constraint: validator.NotBlank{Message: "Required."}, want: blank, message: "Required."},
		{name: "pointer constraint", value: "", constraint: &validator.NotBlank{}, want: blank},
	})
}

func TestBlank(t *testing.T) {
	notBlank := []string{validator.CodeBlankNotBlank}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Blank{}},
		{name: "empty string", value: "", constraint: validator.Blank{}},
		{name: "nil pointer", value: (*string)(nil), constraint: validator.Blank{}},
		{name: "pointer to empty string", value: ptr(""), constraint: validator.Blank{}},
		{name: "string", value: "a", constraint: validator.Blank{}, want: notBlank, message: "This value should be blank."},
		{name: "whitespace", value: " ", constraint: validator.Blank{}, want: notBlank},
		{name: "zero", value: 0, constraint: validator.Blank{}, want: notBlank},
		{name: "false", value: false, constraint: validator.Blank{}, want: notBlank},
		{name: "empty slice", value: []string{}, constraint: validator.Blank{}, want: notBlank},
	})
}

func TestNotNullAndIsNull(t *testing.T) {
	isNull := []string{validator.CodeNotNullIsNull}
	notNull := []string{validator.CodeIsNullNotNull}
	var nilAny any
	values := []struct {
		name  string
		value any
		null  bool
	}{
		{"nil", nil, true},
		{"nil interface", nilAny, true},
		{"nil pointer", (*int)(nil), true},
		{"pointer to nil pointer", ptr((*int)(nil)), true},
		{"nil slice", []int(nil), true},
		{"nil map", map[string]int(nil), true},
		{"nil func", (func())(nil), true},
		{"empty string", "", false},
		{"zero", 0, false},
		{"false", false, false},
		{"empty slice", []int{}, false},
		{"empty map", map[string]int{}, false},
		{"pointer to zero", ptr(0), false},
		{"zero struct", time.Time{}, false},
	}
	var cases []testCase
	for _, v := range values {
		notNullCase := testCase{name: "NotNull/" + v.name, value: v.value, constraint: validator.NotNull{}}
		isNullCase := testCase{name: "IsNull/" + v.name, value: v.value, constraint: validator.IsNull{}}
		if v.null {
			notNullCase.want, notNullCase.message = isNull, "This value should not be null."
		} else {
			isNullCase.want, isNullCase.message = notNull, "This value should be null."
		}
		cases = append(cases, notNullCase, isNullCase)
	}
	runCases(t, cases)
}

func TestIsTrueAndIsFalse(t *testing.T) {
	notTrue := []string{validator.CodeIsTrueNotTrue}
	notFalse := []string{validator.CodeIsFalseNotFalse}
	runCases(t, []testCase{
		{name: "IsTrue/true", value: true, constraint: validator.IsTrue{}},
		{name: "IsTrue/nil", value: nil, constraint: validator.IsTrue{}},
		{name: "IsTrue/nil pointer", value: (*bool)(nil), constraint: validator.IsTrue{}},
		{name: "IsTrue/pointer to true", value: ptr(true), constraint: validator.IsTrue{}},
		{name: "IsTrue/int 1", value: 1, constraint: validator.IsTrue{}},
		{name: "IsTrue/uint 1", value: uint8(1), constraint: validator.IsTrue{}},
		{name: "IsTrue/string 1", value: "1", constraint: validator.IsTrue{}},
		{name: "IsTrue/false", value: false, constraint: validator.IsTrue{}, want: notTrue, message: "This value should be true."},
		{name: "IsTrue/pointer to false", value: ptr(false), constraint: validator.IsTrue{}, want: notTrue},
		{name: "IsTrue/int 2", value: 2, constraint: validator.IsTrue{}, want: notTrue},
		{name: "IsTrue/int -1", value: -1, constraint: validator.IsTrue{}, want: notTrue},
		{name: "IsTrue/float 1", value: 1.0, constraint: validator.IsTrue{}, want: notTrue},
		{name: "IsTrue/string true", value: "true", constraint: validator.IsTrue{}, want: notTrue},
		{name: "IsTrue/struct", value: struct{}{}, constraint: validator.IsTrue{}, want: notTrue},

		{name: "IsFalse/false", value: false, constraint: validator.IsFalse{}},
		{name: "IsFalse/nil", value: nil, constraint: validator.IsFalse{}},
		{name: "IsFalse/int 0", value: 0, constraint: validator.IsFalse{}},
		{name: "IsFalse/uint 0", value: uint(0), constraint: validator.IsFalse{}},
		{name: "IsFalse/string 0", value: "0", constraint: validator.IsFalse{}},
		{name: "IsFalse/true", value: true, constraint: validator.IsFalse{}, want: notFalse, message: "This value should be false."},
		{name: "IsFalse/int 1", value: 1, constraint: validator.IsFalse{}, want: notFalse},
		{name: "IsFalse/empty string", value: "", constraint: validator.IsFalse{}, want: notFalse},
		{name: "IsFalse/float 0", value: 0.0, constraint: validator.IsFalse{}, want: notFalse},
	})
}

type invoice struct{ Number string }

func TestType(t *testing.T) {
	invalid := []string{validator.CodeTypeInvalid}
	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.Type{Type: "string"}},
		{name: "string", value: "a", constraint: validator.Type{Type: "string"}},
		{name: "pointer to string", value: ptr("a"), constraint: validator.Type{Type: "string"}},
		{name: "int is not string", value: 1, constraint: validator.Type{Type: "string"}, want: invalid, message: "This value should be of type string."},
		{name: "int", value: int16(1), constraint: validator.Type{Type: "int"}},
		{name: "uint is integer", value: uint(1), constraint: validator.Type{Type: "integer"}},
		{name: "float is not int", value: 1.0, constraint: validator.Type{Type: "int"}, want: invalid},
		{name: "float", value: float32(1), constraint: validator.Type{Type: "float"}},
		{name: "int is not float", value: 1, constraint: validator.Type{Type: "float"}, want: invalid},
		{name: "bool", value: true, constraint: validator.Type{Type: "BOOL"}},
		{name: "number", value: 1.5, constraint: validator.Type{Type: "number"}},
		{name: "NaN is not a number", value: math.NaN(), constraint: validator.Type{Type: "number"}, want: invalid},
		{name: "finite-float", value: math.Inf(1), constraint: validator.Type{Type: "finite-float"}, want: invalid},
		{name: "finite-number accepts int", value: 3, constraint: validator.Type{Type: "finite-number"}},
		{name: "numeric string", value: "-12.5e3", constraint: validator.Type{Type: "numeric"}},
		{name: "numeric rejects words", value: "12abc", constraint: validator.Type{Type: "numeric"}, want: invalid},
		{name: "numeric rejects empty", value: "", constraint: validator.Type{Type: "numeric"}, want: invalid},
		{name: "scalar", value: "a", constraint: validator.Type{Type: "scalar"}},
		{name: "slice is not scalar", value: []int{1}, constraint: validator.Type{Type: "scalar"}, want: invalid},
		{name: "array", value: map[string]int{}, constraint: validator.Type{Type: "array"}},
		{name: "list", value: []int{}, constraint: validator.Type{Type: "list"}},
		{name: "map is not a list", value: map[string]int{}, constraint: validator.Type{Type: "list"}, want: invalid},
		{name: "associative_array", value: map[string]int{}, constraint: validator.Type{Type: "associative_array"}},
		{name: "object", value: invoice{}, constraint: validator.Type{Type: "object"}},
		{name: "callable", value: func() {}, constraint: validator.Type{Type: "callable"}},
		{name: "digit", value: "0123", constraint: validator.Type{Type: "digit"}},
		{name: "digit rejects letters", value: "12a", constraint: validator.Type{Type: "digit"}, want: invalid},
		{name: "digit rejects empty", value: "", constraint: validator.Type{Type: "digit"}, want: invalid},
		{name: "alpha rejects unicode letters", value: "é", constraint: validator.Type{Type: "alpha"}, want: invalid},
		{name: "go type name", value: time.Now(), constraint: validator.Type{Type: "time.Time"}},
		{name: "go type name of a local type", value: invoice{}, constraint: validator.Type{Type: "validator_test.invoice"}},
		{name: "unknown name", value: "a", constraint: validator.Type{Type: "nope"}, want: invalid},
		{name: "union", value: 1, constraint: validator.Type{Types: []string{"string", "int"}}},
		{
			name: "union failing", value: true, constraint: validator.Type{Type: "string", Types: []string{"int"}},
			want: invalid, message: "This value should be of type string|int.",
		},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no type", value: "a", constraint: validator.Type{}},
	})
}
