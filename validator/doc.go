// Package validator validates values and structs against constraints. It is
// the Go counterpart of the Symfony Validator component: same vocabulary
// (constraints, violations, property paths, execution context), same default
// messages and error codes, expressed as idiomatic Go on the standard library.
//
// # Declaring constraints
//
// Symfony attaches constraints with attributes (#[Assert\NotBlank]) or with
// the static loadValidatorMetadata(ClassMetadata $metadata) method. Go has no
// attributes and struct tags are not checked by the compiler, so this package
// uses the loadValidatorMetadata shape: a struct implements [Constrained] on
// its pointer receiver and references its own fields by pointer. A typo in a
// field or constraint name is a compile error.
//
//	type SignUp struct {
//		Email    string   `json:"email"`
//		Password string   `json:"password"`
//		Age      *int     `json:"age"`
//		Tags     []string `json:"tags"`
//		Address  Address  `json:"address"`
//	}
//
//	func (s *SignUp) Constraints(m *validator.Metadata) {
//		m.Property(&s.Email, validator.NotBlank{}, validator.Email{})
//		m.Property(&s.Password, validator.NotBlank{}, validator.Length{Min: 12, Max: 4096})
//		m.Property(&s.Age, validator.Range{Min: validator.Num(18)})
//		m.Property(&s.Tags, validator.Count{Max: 5}, validator.All{Constraints: []validator.Constraint{validator.Length{Min: 2}}})
//		m.Property(&s.Address, validator.Valid{}) // cascade
//		m.Class(validator.Callback{Func: func(ctx *validator.Context) {
//			if s.Password == s.Email {
//				ctx.BuildViolation("The password must differ from the email.").AtPath("password").Add()
//			}
//		}})
//	}
//
// Constraints is called once per validated instance, so constraints may read
// the receiver: validator.GreaterThan{Value: s.StartsAt} compares against
// another field, which is what Symfony's propertyPath option does.
//
// Constraints runs on the data being validated, so it must not dereference a
// pointer the input may leave nil. This includes a Constraints method
// promoted from an embedded pointer: with type Post struct{ *Base }, a body
// that omits the fields of Base leaves Post.Base nil, Go calls the promoted
// (*Base).Constraints on a nil receiver, and &b.ID panics. The validator
// cannot tell a promoted method from a declared one through reflection, so it
// cannot skip it. Embed Base by value, or declare Constraints on Post and
// guard the pointer:
//
//	func (p *Post) Constraints(m *validator.Metadata) {
//		if p.Base != nil {
//			p.Base.Constraints(m)
//		}
//		m.Property(&p.Title, validator.NotBlank{})
//	}
//
// # Validating
//
//	v := validator.New()
//	violations, err := v.Validate(ctx, &signUp)
//	if err != nil {
//		// programmer or usage error, or ctx cancelled: never a validation failure
//	}
//	if violations.Has() {
//		return violations.AsError() // *validator.ValidationFailedError
//	}
//
// A raw value is validated against explicit constraints, like Symfony's
// $validator->validate($value, [new NotBlank()]):
//
//	violations, err := v.Validate(ctx, input, validator.NotBlank{}, validator.Email{})
//
// # Null and empty values
//
// As in Symfony, every constraint except [NotBlank], [NotNull], [IsNull] and
// [Blank] ignores null values: an untyped nil, a nil pointer or a nil
// interface. Pointers to scalars (*string, *int) are dereferenced before
// validation. As in Symfony too, the string constraints ([Email], [URL],
// [Regex], [UUID], [IP], [Hostname], [JSON], [Date], [DateTime], [Time]) also
// ignore the empty string, the Go zero value of an absent field; use
// [NotBlank] to forbid emptiness. [Length] is the exception, as in Symfony
// since 6.0: Length{Min: 3} rejects "". Declare an optional field that has a
// minimum length as a *string, which stays nil when the input omits it.
//
// A nil slice or map is null for [NotNull], [IsNull] and [NotBlank], and an
// empty collection for the collection constraints ([Count], [Choice] with
// Multiple, [All], [Unique]), because that is what len reports in Go.
//
// # Violations and property paths
//
// A [Violation] carries the rendered message, its template and parameters,
// the Symfony error code and the property path in Symfony syntax:
// "address.city", "tags[2]", "items[0].price", and "" for the root. Property
// names come from the json tag by default, see [WithPropertyNamer].
//
// # Custom constraints
//
// Any type implementing [Constraint] is a constraint:
//
//	type ContainsAlphanumeric struct{}
//
//	func (ContainsAlphanumeric) Validate(value any, ctx *validator.Context) {
//		s, ok := validator.Indirect(value).(string)
//		if !ok || s == "" {
//			return
//		}
//		if !alphanumeric.MatchString(s) {
//			ctx.AddViolation("The string {{ string }} contains an illegal character.", "{{ string }}", validator.FormatValue(s))
//		}
//	}
//
// # Concurrency
//
// A [Validator] is immutable after [New] and safe for concurrent use. The
// built-in constraints are plain values without shared state.
package validator
