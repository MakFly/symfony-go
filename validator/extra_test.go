package validator_test

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

func TestContextValidateCascades(t *testing.T) {
	cascade := func(value any, subPath string) validator.Constraint {
		return validator.Callback{Func: func(ctx *validator.Context) { ctx.Validate(value, subPath) }}
	}
	bad := item{Price: 1}
	tests := []struct {
		name       string
		constraint validator.Constraint
		want       []string
	}{
		{"struct", cascade(bad, "item"), []string{"item.name"}},
		{"pointer", cascade(&bad, "[3]"), []string{"[3].name"}},
		{"slice", cascade([]item{bad}, "items"), []string{"items[0].name"}},
		{"same path", cascade(bad, ""), []string{"name"}},
		{"nil is skipped", cascade(nil, "item"), nil},
		{"nil pointer is skipped", cascade((*item)(nil), "item"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paths(validate(t, "root", tt.constraint)); !slices.Equal(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
		})
	}
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "scalar", value: "root", constraint: cascade("scalar", "item")},
	})
}

func TestErrorMessages(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			"unexpected type",
			validateError(t, []any{"a", 5}, validator.All{Constraints: []validator.Constraint{validator.Length{Min: 1}}}),
			`validator: at "[1]": Length: expected a string, a []byte or a fmt.Stringer, got int`,
		},
		{
			"constraint definition",
			validateError(t, "a", validator.Length{}),
			"validator: Length: either Min, Max or Exactly must be set",
		},
		{
			"metadata",
			validateError(t, &badMetadata{arg: 3}),
			"validator: metadata of validator_test.badMetadata: Property expects a non-nil pointer to a field, got int",
		},
		{
			"metadata outside of a validator",
			&validator.MetadataError{Reason: "broken"},
			"metadata: broken",
		},
		{
			"nil value",
			validateError(t, (*signUp)(nil)),
			"validator: cannot validate a nil *validator_test.signUp without constraints",
		},
		{
			"scalar value",
			validateError(t, 3),
			"validator: cannot validate a value of type int automatically, provide a constraint",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("error = %q\nwant    %q", got, tt.want)
			}
		})
	}

	t.Run("fields", func(t *testing.T) {
		var unexpected *validator.UnexpectedTypeError
		if err := validateError(t, 5, validator.Email{}); !errors.As(err, &unexpected) {
			t.Fatalf("error = %v", err)
		}
		if unexpected.Constraint != "Email" || unexpected.Value != 5 || unexpected.Expected == "" {
			t.Errorf("UnexpectedTypeError = %+v", unexpected)
		}
		var definition *validator.ConstraintDefinitionError
		if err := validateError(t, 5, validator.Range{}); !errors.As(err, &definition) {
			t.Fatalf("error = %v", err)
		}
		if definition.Constraint != "Range" || definition.Reason == "" {
			t.Errorf("ConstraintDefinitionError = %+v", definition)
		}
	})
}

func TestNumbersOfEveryKind(t *testing.T) {
	big := uint64(math.MaxUint64)
	runCases(t, []testCase{
		{name: "uint against uint", value: uint8(3), constraint: validator.GreaterThan{Value: uint64(2)}},
		{name: "uint against larger uint", value: uint8(3), constraint: validator.GreaterThan{Value: big}, want: []string{validator.CodeGreaterThanTooLow}, message: "This value should be greater than 18446744073709551615."},
		{name: "uint against float", value: big, constraint: validator.GreaterThan{Value: 1.8e19}},
		{name: "float against uint", value: 1.9e19, constraint: validator.GreaterThan{Value: big}},
		{name: "float below uint", value: 1.8e19, constraint: validator.GreaterThan{Value: big}, want: []string{validator.CodeGreaterThanTooLow}},
		{name: "uint is not zero", value: uint(1), constraint: validator.DivisibleBy{Value: uint(1)}},
		{name: "uint divisor", value: 9, constraint: validator.DivisibleBy{Value: uint8(3)}},
		{name: "uint by float", value: uint(9), constraint: validator.DivisibleBy{Value: 4.5}},
		{name: "infinity is not divisible", value: math.Inf(-1), constraint: validator.DivisibleBy{Value: 2}, want: []string{validator.CodeDivisibleByNotDivisible}, message: "This value should be a multiple of 2."},
		{name: "small float", value: 1e-9, constraint: validator.EqualTo{Value: 0}, want: []string{validator.CodeEqualToNotEqual}},
		{name: "negative infinity", value: math.Inf(-1), constraint: validator.Range{Min: 0}, want: []string{validator.CodeRangeTooLow}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "zero uint divisor", value: 1, constraint: validator.DivisibleBy{Value: uint(0)}},
		{name: "NaN divisor", value: 1, constraint: validator.DivisibleBy{Value: math.NaN()}},
	})

	formats := []struct {
		value any
		want  string
	}{
		{math.Inf(1), "INF"},
		{math.Inf(-1), "-INF"},
		{math.NaN(), "NAN"},
		{1e-9, "1e-09"},
		{0.0, "0"},
	}
	for _, f := range formats {
		if got := validator.FormatValue(f.value); got != f.want {
			t.Errorf("FormatValue(%v) = %q, want %q", f.value, got, f.want)
		}
	}
}

func TestCharacterClasses(t *testing.T) {
	invalid := []string{validator.CodeTypeInvalid}
	tests := []struct {
		class   string
		valid   string
		invalid string
	}{
		{"alnum", "aZ09", "a-b"},
		{"alpha", "aZ", "a1"},
		{"cntrl", "\t\n\x7f", "a"},
		{"digit", "0123456789", "1.5"},
		{"graph", "a!~", "a b"},
		{"lower", "abc", "aBc"},
		{"print", "a b~", "a\tb"},
		{"punct", "!?#~", "a!"},
		{"space", " \t\n\v\f\r", "a b"},
		{"upper", "ABC", "AbC"},
		{"xdigit", "09afAF", "g"},
	}
	var cases []testCase
	for _, tt := range tests {
		constraint := validator.Type{Type: tt.class}
		cases = append(cases,
			testCase{name: tt.class + "/valid", value: tt.valid, constraint: constraint},
			testCase{name: tt.class + "/invalid", value: tt.invalid, constraint: constraint, want: invalid},
			testCase{name: tt.class + "/empty", value: "", constraint: constraint, want: invalid},
			testCase{name: tt.class + "/not a string", value: 1, constraint: constraint, want: invalid},
		)
	}
	runCases(t, cases)
}

func TestMapKeysAreVisitedInOrder(t *testing.T) {
	notBlank := validator.All{Constraints: []validator.Constraint{validator.NotBlank{}}}
	tests := []struct {
		name  string
		value any
		want  []string
	}{
		{"mixed keys behind an interface", map[any]string{"b": "", 2: "", "a": "", 1: "", 1.5: ""}, []string{"[1]", "[1.5]", "[2]", "[a]", "[b]"}},
		{"bool keys", map[bool]string{true: "", false: ""}, []string{"[false]", "[true]"}},
		{"struct keys", map[struct{ A int }]string{{2}: "", {1}: ""}, []string{"[{1}]", "[{2}]"}},
		{"float keys", map[float64]string{2.5: "", -1: ""}, []string{"[-1]", "[2.5]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paths(validate(t, tt.value, notBlank)); !slices.Equal(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
		})
	}
}

type selfEmbedding struct {
	*selfEmbedding
	Name string `json:"name"`
	arg  any
}

func (s *selfEmbedding) Constraints(m *validator.Metadata) {
	m.Property(s.arg, validator.NotBlank{})
}

func TestEmbeddedPointerCycle(t *testing.T) {
	s := &selfEmbedding{}
	s.selfEmbedding = s
	s.arg = &s.Name
	if got, want := paths(validate(t, s)), []string{"name"}; !slices.Equal(got, want) {
		t.Errorf("paths = %q, want %q", got, want)
	}

	local := ""
	s.arg = &local
	var metadataErr *validator.MetadataError
	if err := validateError(t, s); !errors.As(err, &metadataErr) {
		t.Errorf("error = %v, want a MetadataError", err)
	}
}
