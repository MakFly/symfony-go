package validator_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

func TestViolationList(t *testing.T) {
	var empty validator.ViolationList
	if empty.Len() != 0 || empty.Has() || empty.String() != "" || empty.ForPath("") != nil {
		t.Errorf("empty list: Len = %d, Has = %t, String = %q", empty.Len(), empty.Has(), empty.String())
	}
	if err := empty.AsError(); err != nil {
		t.Errorf("AsError() of an empty list = %v, want nil", err)
	}

	list := validate(t, &signUp{Email: "x", Password: "x"})
	if list.Len() != 4 || !list.Has() {
		t.Fatalf("Len = %d, Has = %t, want 4 violations:\n%s", list.Len(), list.Has(), list)
	}
	wantString := "email: This value is not a valid email address.\n" +
		"password: This value is too short. It should have 12 characters or more.\n" +
		"address.city: This value should not be blank.\n" +
		"password: The password must differ from the email."
	if list.String() != wantString {
		t.Errorf("String() =\n%s\nwant\n%s", list, wantString)
	}

	tests := []struct {
		path string
		want int
	}{
		{"password", 2},
		{"email", 1},
		{"address.city", 1},
		{"address", 0},
		{"", 0},
		{"Password", 0},
	}
	for _, tt := range tests {
		if got := list.ForPath(tt.path).Len(); got != tt.want {
			t.Errorf("ForPath(%q).Len() = %d, want %d", tt.path, got, tt.want)
		}
	}

	root := validate(t, "", validator.NotBlank{})
	if root.ForPath("").Len() != 1 || root.String() != "This value should not be blank." {
		t.Errorf("root violation: ForPath(\"\") = %v, String() = %q", root.ForPath(""), root.String())
	}
}

func TestAsError(t *testing.T) {
	list := validate(t, &signUp{Email: "x", Password: "x"})
	err := fmt.Errorf("sign up: %w", list.AsError())

	var failed *validator.ValidationFailedError
	if !errors.As(err, &failed) {
		t.Fatalf("errors.As did not find a ValidationFailedError in %v", err)
	}
	if failed.Violations.Len() != list.Len() {
		t.Errorf("the error carries %d violations, want %d", failed.Violations.Len(), list.Len())
	}

	tests := []struct {
		name string
		list validator.ViolationList
		want string
	}{
		{"one on the root", validate(t, "", validator.NotBlank{}), "validation failed: This value should not be blank."},
		{"one on a property", list[:1], "validation failed: email: This value is not a valid email address."},
		{"several", list[2:], "validation failed with 2 violations: address.city: This value should not be blank.; password: The password must differ from the email."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.list.AsError().Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := (&validator.ValidationFailedError{}).Error(); got != "validation failed" {
		t.Errorf("Error() of an empty error = %q", got)
	}
}

func TestViolationJSON(t *testing.T) {
	// The callback of signUp holds a func, which encoding/json cannot encode,
	// and the invalid value is the password.
	list := validate(t, &signUp{Email: "secret@example.com", Password: "secret@example.com", Address: address{City: "Paris"}})
	got, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"propertyPath":"password","message":"The password must differ from the email.","code":"same-as-email"}]`
	if string(got) != want {
		t.Errorf("JSON = %s\nwant   %s", got, want)
	}

	noCode := validate(t, 1, validator.Callback{Func: func(ctx *validator.Context) { ctx.AddViolation("No code.") }})
	got, err = json.Marshal(noCode[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"propertyPath":"","message":"No code."}`; string(got) != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestFormatValue(t *testing.T) {
	var nilAny any
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"nil", nil, "null"},
		{"nil interface", nilAny, "null"},
		{"nil pointer", (*int)(nil), "null"},
		{"nil slice", []int(nil), "null"},
		{"string", "a b", `"a b"`},
		{"empty string", "", `""`},
		{"named string", status("draft"), `"draft"`},
		{"pointer to string", ptr("a"), `"a"`},
		{"true", true, "true"},
		{"false", false, "false"},
		{"int", -42, "-42"},
		{"uint64", uint64(18446744073709551615), "18446744073709551615"},
		{"float", 1.5, "1.5"},
		{"whole float", 3.0, "3"},
		{"float32", float32(0.1), "0.1"},
		{"large float", 1e25, "1e+25"},
		{"slice", []int{1}, "array"},
		{"map", map[string]int{}, "array"},
		{"array", [2]int{}, "array"},
		{"struct", struct{ A int }{1}, "object"},
		{"stringer", label{"hello"}, "hello"},
		{"stringer on pointer receiver", &pointerLabel{"hello"}, "hello"},
		{"func", func() {}, "object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validator.FormatValue(tt.value); got != tt.want {
				t.Errorf("FormatValue(%#v) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestIndirect(t *testing.T) {
	var nilAny any
	if got := validator.Indirect(nil); got != nil {
		t.Errorf("Indirect(nil) = %v", got)
	}
	if got := validator.Indirect(nilAny); got != nil {
		t.Errorf("Indirect(nil interface) = %v", got)
	}
	if got := validator.Indirect((*string)(nil)); got != nil {
		t.Errorf("Indirect(nil pointer) = %#v, want an untyped nil", got)
	}
	if got := validator.Indirect(ptr(ptr("a"))); got != "a" {
		t.Errorf("Indirect(**string) = %#v, want \"a\"", got)
	}
	if got := validator.Indirect(7); got != 7 {
		t.Errorf("Indirect(7) = %#v", got)
	}
	if got, ok := validator.Indirect([]int(nil)).([]int); !ok || got != nil {
		t.Errorf("Indirect(nil slice) = %#v, want the nil slice", got)
	}
}
