package validator_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/MakFly/symfony-go/validator"
)

type Address struct {
	Street string `json:"street"`
	City   string `json:"city"`
}

func (a *Address) Constraints(m *validator.Metadata) {
	m.Property(&a.City, validator.NotBlank{})
}

type SignUp struct {
	Email    string   `json:"email"`
	Password string   `json:"password"`
	Age      *int     `json:"age"`
	Tags     []string `json:"tags"`
	Address  Address  `json:"address"`
}

// Symfony: public static function loadValidatorMetadata(ClassMetadata $metadata)
func (s *SignUp) Constraints(m *validator.Metadata) {
	m.Property(&s.Email, validator.NotBlank{}, validator.Email{})
	m.Property(&s.Password, validator.NotBlank{}, validator.Length{Min: 12, Max: 4096})
	m.Property(&s.Age, validator.Range{Min: validator.Num(18)})
	m.Property(&s.Tags, validator.Count{Max: 5}, validator.All{Constraints: []validator.Constraint{validator.Length{Min: 2}}})
	m.Property(&s.Address, validator.Valid{}) // cascade
	m.Class(validator.Callback{Func: func(ctx *validator.Context) {
		if s.Password != "" && s.Password == s.Email {
			ctx.BuildViolation("The password must differ from the email.").AtPath("password").Add()
		}
	}})
}

func ExampleValidator_Validate() {
	age := 16
	input := &SignUp{
		Email:    "alice@example",
		Password: "hunter2",
		Age:      &age,
		Tags:     []string{"go", "x"},
	}

	v := validator.New()
	violations, err := v.Validate(context.Background(), input)
	if err != nil {
		panic(err) // a usage error, never a validation failure
	}
	for _, violation := range violations {
		fmt.Printf("%s: %s\n", violation.PropertyPath, violation.Message)
	}

	// Output:
	// email: This value is not a valid email address.
	// password: This value is too short. It should have 12 characters or more.
	// age: This value should be 18 or more.
	// tags[1]: This value is too short. It should have 2 characters or more.
	// address.city: This value should not be blank.
}

func ExampleValidator_Validate_value() {
	v := validator.New()
	violations, _ := v.Validate(context.Background(), "hello",
		validator.Length{Min: 8},
		validator.Regex{Pattern: `\d`, Message: "This value should contain a digit."},
	)
	fmt.Println(violations)

	// Output:
	// This value is too short. It should have 8 characters or more.
	// This value should contain a digit.
}

func ExampleViolationList_AsError() {
	v := validator.New()
	violations, _ := v.Validate(context.Background(), &Address{})

	err := violations.AsError()
	var failed *validator.ValidationFailedError
	if errors.As(err, &failed) {
		fmt.Println(failed.Violations[0].Code == validator.CodeNotBlankIsBlank)
	}
	fmt.Println(err)

	// Output:
	// true
	// validation failed: city: This value should not be blank.
}

func ExampleWithTranslator() {
	catalog := map[string]string{
		"This value should not be blank.": "Cette valeur ne doit pas être vide.",
	}
	v := validator.New(validator.WithTranslator(func(message string, _ map[string]string) string {
		if translated, ok := catalog[message]; ok {
			return translated
		}
		return message
	}))
	violations, _ := v.Validate(context.Background(), "", validator.NotBlank{})
	fmt.Println(violations)

	// Output:
	// Cette valeur ne doit pas être vide.
}
