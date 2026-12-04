package validator_test

import (
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

func TestChoice(t *testing.T) {
	noSuchChoice := []string{validator.CodeChoiceNoSuchChoice}
	letters := validator.Choices("a", "b", "c")
	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.Choice{Choices: letters}},
		{name: "nil pointer is ignored", value: (*string)(nil), constraint: validator.Choice{Choices: letters}},
		{name: "valid", value: "a", constraint: validator.Choice{Choices: letters}},
		{name: "pointer", value: ptr("b"), constraint: validator.Choice{Choices: letters}},
		{name: "named string type", value: status("c"), constraint: validator.Choice{Choices: letters}},
		{name: "invalid", value: "z", constraint: validator.Choice{Choices: letters}, want: noSuchChoice, message: "The value you selected is not a valid choice."},
		{name: "empty string is a value", value: "", constraint: validator.Choice{Choices: letters}, want: noSuchChoice},
		{name: "case matters", value: "A", constraint: validator.Choice{Choices: letters}, want: noSuchChoice},
		{name: "numbers across kinds", value: int64(2), constraint: validator.Choice{Choices: validator.Choices(1, 2, 3)}},
		{name: "number against strings", value: 1, constraint: validator.Choice{Choices: letters}, want: noSuchChoice},
		{name: "empty choices", value: "a", constraint: validator.Choice{Choices: []any{}}, want: noSuchChoice},
		{name: "callback", value: "b", constraint: validator.Choice{Callback: func() []any { return letters }}},
		{name: "callback, invalid", value: "z", constraint: validator.Choice{Callback: func() []any { return letters }}, want: noSuchChoice},
		{
			name: "choices parameter", value: "z", constraint: validator.Choice{Choices: letters, Message: "{{ value }} is not one of {{ choices }}."},
			want: noSuchChoice, message: `"z" is not one of "a", "b", "c".`,
		},

		{name: "multiple/valid", value: []string{"a", "c"}, constraint: validator.Choice{Choices: letters, Multiple: true}},
		{name: "multiple/empty", value: []string{}, constraint: validator.Choice{Choices: letters, Multiple: true}},
		{name: "multiple/array", value: [2]string{"a", "b"}, constraint: validator.Choice{Choices: letters, Multiple: true}},
		{name: "multiple/invalid element", value: []string{"a", "z"}, constraint: validator.Choice{Choices: letters, Multiple: true}, want: noSuchChoice, message: "One or more of the given values is invalid."},
		{name: "multiple/pointer elements", value: []*string{ptr("a"), ptr("z")}, constraint: validator.Choice{Choices: letters, Multiple: true}, want: noSuchChoice},
		{name: "multiple/min", value: []string{"a", "b"}, constraint: validator.Choice{Choices: letters, Multiple: true, Min: 2}},
		{
			name: "multiple/too few", value: []string{"a"}, constraint: validator.Choice{Choices: letters, Multiple: true, Min: 2},
			want: []string{validator.CodeChoiceTooFew}, message: "You must select at least 2 choices.",
		},
		{
			name: "multiple/nil slice has no element", value: []string(nil), constraint: validator.Choice{Choices: letters, Multiple: true, Min: 1},
			want: []string{validator.CodeChoiceTooFew}, message: "You must select at least 1 choice.",
		},
		{name: "multiple/max", value: []string{"a", "b"}, constraint: validator.Choice{Choices: letters, Multiple: true, Max: 2}},
		{
			name: "multiple/too many", value: []string{"a", "b"}, constraint: validator.Choice{Choices: letters, Multiple: true, Max: 1},
			want: []string{validator.CodeChoiceTooMany}, message: "You must select at most 1 choice.",
		},
		{name: "multiple/invalid element wins over count", value: []string{"z"}, constraint: validator.Choice{Choices: letters, Multiple: true, Min: 2}, want: noSuchChoice},
	})

	t.Run("multiple/invalid value is the element", func(t *testing.T) {
		violations := validate(t, []string{"a", "z"}, validator.Choice{Choices: letters, Multiple: true})
		if len(violations) != 1 || violations[0].InvalidValue != "z" {
			t.Fatalf("violations = %#v, want one with the invalid value \"z\"", violations)
		}
	})

	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no choices", value: "a", constraint: validator.Choice{}},
		{name: "negative min", value: []string{"a"}, constraint: validator.Choice{Choices: letters, Multiple: true, Min: -1}},
		{name: "max below min", value: []string{"a"}, constraint: validator.Choice{Choices: letters, Multiple: true, Min: 3, Max: 2}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "multiple on a scalar", value: "a", constraint: validator.Choice{Choices: letters, Multiple: true}},
		{name: "multiple on a map", value: map[string]string{"k": "a"}, constraint: validator.Choice{Choices: letters, Multiple: true}},
	})
}

func TestCount(t *testing.T) {
	tooFew := []string{validator.CodeCountTooFew}
	tooMany := []string{validator.CodeCountTooMany}
	notEqual := []string{validator.CodeCountNotEqual}
	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.Count{Min: 1}},
		{name: "nil pointer is ignored", value: (*[]int)(nil), constraint: validator.Count{Min: 1}},
		{name: "min boundary", value: []int{1}, constraint: validator.Count{Min: 1}},
		{name: "empty slice", value: []int{}, constraint: validator.Count{Min: 1}, want: tooFew, message: "This collection should contain 1 element or more."},
		{name: "nil slice has no element", value: []int(nil), constraint: validator.Count{Min: 1}, want: tooFew},
		{name: "nil map has no element", value: map[string]int(nil), constraint: validator.Count{Min: 2}, want: tooFew, message: "This collection should contain 2 elements or more."},
		{name: "max boundary", value: []int{1, 2}, constraint: validator.Count{Max: 2}},
		{name: "above max", value: []int{1, 2, 3}, constraint: validator.Count{Max: 2}, want: tooMany, message: "This collection should contain 2 elements or less."},
		{name: "map", value: map[string]int{"a": 1, "b": 2}, constraint: validator.Count{Max: 1}, want: tooMany, message: "This collection should contain 1 element or less."},
		{name: "array", value: [3]int{}, constraint: validator.Count{Min: 4}, want: tooFew},
		{name: "pointer to slice", value: &[]int{1, 2, 3}, constraint: validator.Count{Max: 2}, want: tooMany},
		{name: "exactly", value: []int{1, 2}, constraint: validator.Count{Exactly: 2}},
		{name: "exactly, too few", value: []int{1}, constraint: validator.Count{Exactly: 2}, want: notEqual, message: "This collection should contain exactly 2 elements."},
		{name: "exactly, too many", value: []int{1, 2}, constraint: validator.Count{Min: 1, Max: 1}, want: notEqual, message: "This collection should contain exactly 1 element."},
		{name: "divisible", value: []int{1, 2, 3, 4}, constraint: validator.Count{DivisibleBy: 2}},
		{name: "zero is divisible", value: []int{}, constraint: validator.Count{DivisibleBy: 2}},
		{
			name: "not divisible", value: []int{1, 2, 3}, constraint: validator.Count{DivisibleBy: 2},
			want: []string{validator.CodeCountNotDivisibleBy}, message: "The number of elements in this collection should be a multiple of 2.",
		},
		{name: "count wins over divisibility", value: []int{1, 2, 3}, constraint: validator.Count{Max: 2, DivisibleBy: 2}, want: tooMany},
		{name: "custom message", value: []int{}, constraint: validator.Count{Min: 2, MinMessage: "{{ count }} of {{ limit }}."}, want: tooFew, message: "0 of 2."},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no bound", value: []int{}, constraint: validator.Count{}},
		{name: "negative", value: []int{}, constraint: validator.Count{Max: -1}},
		{name: "max below min", value: []int{}, constraint: validator.Count{Min: 3, Max: 1}},
		{name: "negative divisor", value: []int{}, constraint: validator.Count{DivisibleBy: -2}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "string", value: "abc", constraint: validator.Count{Min: 1}},
		{name: "int", value: 3, constraint: validator.Count{Min: 1}},
		{name: "struct", value: struct{}{}, constraint: validator.Count{Min: 1}},
	})
}

func TestUnique(t *testing.T) {
	notUnique := []string{validator.CodeUniqueIsNotUnique}
	lower := func(v any) any {
		if s, ok := v.(string); ok {
			return strings.ToLower(s)
		}
		return v
	}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Unique{}},
		{name: "nil slice", value: []string(nil), constraint: validator.Unique{}},
		{name: "empty", value: []string{}, constraint: validator.Unique{}},
		{name: "unique", value: []string{"a", "b", "A"}, constraint: validator.Unique{}},
		{name: "duplicate", value: []string{"a", "b", "a"}, constraint: validator.Unique{}, want: notUnique, message: "This collection should contain only unique elements."},
		{name: "array", value: [3]int{1, 2, 1}, constraint: validator.Unique{}, want: notUnique},
		{name: "pointer to slice", value: &[]int{1, 1}, constraint: validator.Unique{}, want: notUnique},
		{name: "types are compared strictly", value: []any{1, "1", 1.0, int64(1)}, constraint: validator.Unique{}},
		{name: "nil elements", value: []any{nil, nil}, constraint: validator.Unique{}, want: notUnique},
		{name: "structs", value: []struct{ A, B int }{{1, 2}, {1, 2}}, constraint: validator.Unique{}, want: notUnique},
		{name: "slices of slices", value: [][]int{{1, 2}, {2, 1}, {1, 2}}, constraint: validator.Unique{}, want: notUnique},
		{name: "unique slices of slices", value: [][]int{{1, 2}, {2, 1}}, constraint: validator.Unique{}},
		{name: "maps", value: []map[string]int{{"a": 1}, {"a": 1}}, constraint: validator.Unique{}, want: notUnique},
		{name: "unhashable values behind an interface", value: []any{[]int{1}, "x", []int{1}}, constraint: validator.Unique{}, want: notUnique},
		{name: "normalizer", value: []string{"a", "A"}, constraint: validator.Unique{Normalizer: lower}, want: notUnique},
		{name: "one violation for several duplicates", value: []int{1, 1, 2, 2}, constraint: validator.Unique{}, want: notUnique},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "string", value: "aa", constraint: validator.Unique{}},
		{name: "map", value: map[string]int{}, constraint: validator.Unique{}},
	})
}
