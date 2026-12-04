package validator_test

import (
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

func TestAll(t *testing.T) {
	each := validator.All{Constraints: []validator.Constraint{validator.NotBlank{}, validator.Length{Min: 2}}}
	tests := []struct {
		name  string
		value any
		want  []string // property paths of the violations
	}{
		{name: "nil", value: nil},
		{name: "nil slice", value: []string(nil)},
		{name: "empty slice", value: []string{}},
		{name: "valid", value: []string{"ab", "abc"}},
		{name: "slice", value: []string{"ab", "a", "", "abc"}, want: []string{"[1]", "[2]", "[2]"}}, // "" is blank and too short
		{name: "array", value: [2]string{"a", "ab"}, want: []string{"[0]"}},
		{name: "pointer to slice", value: &[]string{"a"}, want: []string{"[0]"}},
		{name: "pointer elements", value: []*string{ptr("a"), nil, ptr("ab")}, want: []string{"[0]", "[1]"}},
		{name: "map, keys in order", value: map[string]string{"z": "a", "a": "b", "m": "ok"}, want: []string{"[a]", "[z]"}},
		{name: "map with int keys, in numeric order", value: map[int]string{10: "a", 9: "b", 100: "c"}, want: []string{"[9]", "[10]", "[100]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paths(validate(t, tt.value, each)); !slices.Equal(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("nested", func(t *testing.T) {
		nested := validator.All{Constraints: []validator.Constraint{
			validator.Count{Min: 1},
			validator.All{Constraints: []validator.Constraint{validator.Positive{}}},
		}}
		violations := validate(t, [][]int{{1, -1}, {}, {0}}, nested)
		if got, want := paths(violations), []string{"[0][1]", "[1]", "[2][0]"}; !slices.Equal(got, want) {
			t.Errorf("paths = %q, want %q", got, want)
		}
	})

	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "scalar", value: "abc", constraint: each},
		{name: "struct", value: struct{}{}, constraint: each},
		{name: "element of an unsupported type", value: []int{1}, constraint: each},
	})
}

func TestAtLeastOneOf(t *testing.T) {
	failed := []string{validator.CodeAtLeastOneOf}
	hashOrLong := validator.AtLeastOneOf{Constraints: []validator.Constraint{
		validator.Regex{Pattern: regexp.MustCompile(`#`)},
		validator.Length{Min: 10},
	}}
	runCases(t, []testCase{
		{name: "first passes", value: "a#b", constraint: hashOrLong},
		{name: "second passes", value: "abcdefghij", constraint: hashOrLong},
		{name: "both pass", value: "#abcdefghij", constraint: hashOrLong},
		{
			name: "none passes", value: "abc", constraint: hashOrLong, want: failed,
			message: "This value should satisfy at least one of the following constraints: [1] This value is not valid. [2] This value is too short. It should have 10 characters or more.",
		},
		{
			name:  "collection message",
			value: []int{-1},
			constraint: validator.AtLeastOneOf{Constraints: []validator.Constraint{
				validator.Count{Min: 2},
				validator.All{Constraints: []validator.Constraint{validator.Positive{}}},
			}},
			want:    failed,
			message: "This value should satisfy at least one of the following constraints: [1] This collection should contain 2 elements or more. [2] Each element of this collection should satisfy its own set of constraints.",
		},
		{
			name:  "hidden internal messages",
			value: "abc",
			constraint: validator.AtLeastOneOf{
				Constraints:          hashOrLong.Constraints,
				Message:              "Add a hash or make it longer.",
				HideInternalMessages: true,
			},
			want:    failed,
			message: "Add a hash or make it longer.",
		},
		{
			name:       "blank or long enough",
			value:      "",
			constraint: validator.AtLeastOneOf{Constraints: []validator.Constraint{validator.Blank{}, validator.Length{Min: 5}}},
		},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no constraints", value: "a", constraint: validator.AtLeastOneOf{}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "inner usage error", value: 12, constraint: hashOrLong},
	})
}

func TestSequentially(t *testing.T) {
	digits := validator.Sequentially{Constraints: []validator.Constraint{
		validator.NotBlank{},
		validator.Length{Min: 3},
		validator.Regex{Pattern: `^\d+$`},
	}}
	runCases(t, []testCase{
		{name: "valid", value: "123", constraint: digits},
		{name: "stops at the first", value: "", constraint: digits, want: []string{validator.CodeNotBlankIsBlank}},
		{name: "stops at the second", value: "ab", constraint: digits, want: []string{validator.CodeLengthTooShort}},
		{name: "reaches the last", value: "abc", constraint: digits, want: []string{validator.CodeRegexFailed}},
		{name: "empty", value: "abc", constraint: validator.Sequentially{}},
	})

	t.Run("without it, every constraint reports", func(t *testing.T) {
		violations := validate(t, "ab", digits.Constraints...)
		if want := []string{validator.CodeLengthTooShort, validator.CodeRegexFailed}; !slices.Equal(codes(violations), want) {
			t.Errorf("codes = %q, want %q", codes(violations), want)
		}
	})
}

func TestCallback(t *testing.T) {
	even := validator.Callback{Func: func(ctx *validator.Context) {
		n, ok := validator.Indirect(ctx.Value()).(int)
		if ok && n%2 != 0 {
			ctx.AddViolation("{{ value }} is odd.", "{{ value }}", validator.FormatValue(n))
		}
	}}
	runCases(t, []testCase{
		{name: "valid", value: 2, constraint: even},
		{name: "invalid", value: 3, constraint: even, want: []string{""}, message: "3 is odd."},
		{name: "pointer", value: ptr(5), constraint: even, want: []string{""}, message: "5 is odd."},
		{name: "nil", value: nil, constraint: even},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no func", value: 1, constraint: validator.Callback{}},
	})
}

func TestWhen(t *testing.T) {
	isString := func(ctx *validator.Context) bool {
		_, ok := ctx.Value().(string)
		return ok
	}
	when := validator.When{
		Expression:  isString,
		Constraints: []validator.Constraint{validator.Length{Min: 3}},
		Otherwise:   []validator.Constraint{validator.Positive{}},
	}
	runCases(t, []testCase{
		{name: "true branch, valid", value: "abc", constraint: when},
		{name: "true branch, invalid", value: "ab", constraint: when, want: []string{validator.CodeLengthTooShort}},
		{name: "false branch, valid", value: 1, constraint: when},
		{name: "false branch, invalid", value: -1, constraint: when, want: []string{validator.CodeGreaterThanTooLow}},
		{name: "no otherwise", value: -1, constraint: validator.When{Expression: isString, Constraints: when.Constraints}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no expression", value: 1, constraint: validator.When{Constraints: when.Constraints}},
	})
}

// evenLength is a custom constraint, as a user of the package writes one.
type evenLength struct{ Message string }

var errNotAString = errors.New("evenLength: expected a string")

func (c evenLength) Validate(value any, ctx *validator.Context) {
	if value == nil {
		return
	}
	s, ok := validator.Indirect(value).(string)
	if !ok {
		ctx.Fail(errNotAString)
		return
	}
	if len(s)%2 != 0 {
		ctx.BuildViolation(c.Message).
			SetParameter("{{ length }}", validator.FormatValue(len(s))).
			SetCode("even-length").
			Add()
	}
}

func TestCustomConstraint(t *testing.T) {
	constraint := evenLength{Message: "The length {{ length }} is odd."}
	runCases(t, []testCase{
		{name: "valid", value: "ab", constraint: constraint},
		{name: "invalid", value: "abc", constraint: constraint, want: []string{"even-length"}, message: "The length 3 is odd."},
		{name: "pointer", value: ptr("a"), constraint: constraint, want: []string{"even-length"}},
		{name: "nil", value: nil, constraint: constraint},
		{name: "inside all", value: []string{"ab", "a"}, constraint: validator.All{Constraints: []validator.Constraint{constraint}}, want: []string{"even-length"}},
	})

	t.Run("fail", func(t *testing.T) {
		err := validateError(t, 42, constraint)
		if !errors.Is(err, errNotAString) {
			t.Errorf("error = %v, want it to wrap %v", err, errNotAString)
		}
	})
	t.Run("fail reports the property path", func(t *testing.T) {
		err := validateError(t, []any{"ab", 42}, validator.All{Constraints: []validator.Constraint{constraint}})
		if !errors.Is(err, errNotAString) {
			t.Fatalf("error = %v, want it to wrap %v", err, errNotAString)
		}
		if want := `validator: at "[1]": evenLength: expected a string`; err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
	})
	t.Run("only the first failure is kept", func(t *testing.T) {
		first, second := errors.New("first"), errors.New("second")
		err := validateError(t, 1,
			validator.Callback{Func: func(ctx *validator.Context) { ctx.Fail(nil); ctx.Fail(first); ctx.Fail(second) }},
			validator.Callback{Func: func(*validator.Context) { t.Error("a constraint ran after a failure") }},
		)
		if !errors.Is(err, first) || errors.Is(err, second) {
			t.Errorf("error = %v, want the first failure only", err)
		}
	})
	t.Run("odd number of parameters", func(t *testing.T) {
		validateError(t, 1, validator.Callback{Func: func(ctx *validator.Context) {
			ctx.AddViolation("Broken {{ a }}.", "{{ a }}")
		}})
	})
	t.Run("nil constraint", func(t *testing.T) {
		validateError(t, 1, validator.NotNull{}, nil)
	})
}
