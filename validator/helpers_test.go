package validator_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

// testCase validates value against constraint and expects the violation codes
// in want, in order. A nil want means the value is valid.
type testCase struct {
	name       string
	value      any
	constraint validator.Constraint
	want       []string
	// message, when set, is the expected message of the first violation.
	message string
}

func runCases(t *testing.T, cases []testCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Helper()
			violations := validate(t, tc.value, tc.constraint)
			if got := codes(violations); !slices.Equal(got, tc.want) {
				t.Fatalf("codes = %q, want %q\nviolations:\n%s", got, tc.want, violations)
			}
			if tc.message != "" && violations[0].Message != tc.message {
				t.Errorf("message = %q, want %q", violations[0].Message, tc.message)
			}
		})
	}
}

// validate fails the test on a usage error and returns the violations.
func validate(t *testing.T, value any, constraints ...validator.Constraint) validator.ViolationList {
	t.Helper()
	violations, err := validator.New().Validate(context.Background(), value, constraints...)
	if err != nil {
		t.Fatalf("Validate returned an unexpected error: %v", err)
	}
	return violations
}

// validateError expects a usage error and returns it.
func validateError(t *testing.T, value any, constraints ...validator.Constraint) error {
	t.Helper()
	violations, err := validator.New().Validate(context.Background(), value, constraints...)
	if err == nil {
		t.Fatalf("Validate returned no error, violations:\n%s", violations)
	}
	if violations != nil {
		t.Errorf("Validate returned violations along with the error %v:\n%s", err, violations)
	}
	return err
}

// errorCase expects Validate to return an error of type E.
type errorCase struct {
	name       string
	value      any
	constraint validator.Constraint
}

func runErrorCases[E error](t *testing.T, cases []errorCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Helper()
			err := validateError(t, tc.value, tc.constraint)
			var target E
			if !errors.As(err, &target) {
				t.Fatalf("error = %v (%T), want a %T", err, err, target)
			}
		})
	}
}

func codes(violations validator.ViolationList) []string {
	var out []string
	for _, v := range violations {
		out = append(out, v.Code)
	}
	return out
}

func paths(violations validator.ViolationList) []string {
	var out []string
	for _, v := range violations {
		out = append(out, v.PropertyPath)
	}
	return out
}

func ptr[T any](v T) *T { return &v }
