package validator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Constraint is a validation rule. The built-in constraints are plain structs;
// any user type implementing this interface is a custom constraint.
//
// Symfony: a Constraint and its ConstraintValidator, merged into one type.
type Constraint interface {
	// Validate inspects value and reports violations on ctx. It must not
	// panic on unexpected types: report them with ctx.Fail, which
	// [Validator.Validate] surfaces as its returned error.
	//
	// value is passed as it is found: a *string field yields a *string. Use
	// [Indirect] to dereference it.
	Validate(value any, ctx *Context)
}

// Constrained is implemented, on the pointer receiver, by structs that declare
// their own constraints.
//
// Symfony: public static function loadValidatorMetadata(ClassMetadata $metadata).
type Constrained interface {
	// Constraints registers the constraints of the receiver on m. It is called
	// once for every validated instance, with the data to validate already in
	// place, so it must not dereference a pointer of the receiver that may be
	// nil: guard &s.Billing.City with a check on s.Billing, or validate
	// Billing with [Valid]. The same holds for a method promoted from an
	// embedded pointer, which Go calls on a nil receiver when that pointer is
	// nil.
	Constraints(m *Metadata)
}

// Validator validates values against constraints. It is immutable after [New]
// and safe for concurrent use by multiple goroutines.
//
// Symfony: ValidatorInterface.
type Validator struct {
	translator func(message string, params map[string]string) string
	namer      func(reflect.StructField) string
}

// Option configures a [Validator].
type Option func(*Validator)

// WithTranslator sets the hook used to translate violation messages.
//
// The hook receives the message template, which is the translation key (both
// plural forms included, separated by "|"), and the parameters of the
// violation, plus "%count%" when the message is pluralized. It returns the
// translated template. The validator then picks the plural form if the
// returned string still holds several, using the English rule (1 selects the
// first form, any other count the last), and substitutes the parameters. A
// hook may therefore be a plain catalog lookup, or do the whole rendering
// itself. It is called from every goroutine that validates and must be safe
// for concurrent use.
//
// Symfony: the translator and translation domain of the validator builder.
func WithTranslator(translate func(message string, params map[string]string) string) Option {
	return func(v *Validator) { v.translator = translate }
}

// WithPropertyNamer sets the function that names a struct field in property
// paths. The default uses the name of the json tag when there is one, and
// the Go field name otherwise (also when the tag is "-").
//
// Returning an empty string inlines the field: the violations of its own
// fields are reported at the level of its parent. The default namer does this
// for embedded structs without a json name, mirroring encoding/json.
func WithPropertyNamer(name func(reflect.StructField) string) Option {
	return func(v *Validator) { v.namer = name }
}

// New returns a Validator configured with opts.
//
// Symfony: Validation::createValidator().
func New(opts ...Option) *Validator {
	v := &Validator{}
	for _, opt := range opts {
		if opt != nil {
			opt(v)
		}
	}
	return v
}

// Validate validates value and returns the violations found.
//
// With explicit constraints, value is validated against them (Symfony:
// $validator->validate($value, [new NotBlank()])).
//
// Without constraints, value must be a struct, a pointer to a struct, or a
// slice, array or map of them. Every struct that implements [Constrained] is
// validated against its own metadata. A struct passed by value is copied
// first, so that its fields are addressable.
//
// The returned error reports programmer and usage errors only: an invalid
// [Metadata.Property] pointer, a constraint applied to an unsupported type or
// configured incorrectly, a nil value without constraints, or a cancelled
// ctx. Two of them may come from the input: a value nested deeper than
// [ErrMaxDepth] allows, and a String method of the value that panics. A wrong
// type read through an interface (any) is a violation, see
// [UnexpectedTypeError]. Violations are not an error; turn them into one with
// [ViolationList.AsError]. The list is nil whenever the error is not.
func (v *Validator) Validate(ctx context.Context, value any, constraints ...Constraint) (ViolationList, error) {
	if v == nil {
		v = &Validator{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exec := &execution{
		ctx:       ctx,
		validator: v,
		root:      value,
		active:    make(map[visitKey]struct{}),
	}
	root := &Context{exec: exec, value: value}
	switch rv, ok := indirectValue(value); {
	case len(constraints) > 0:
		root.run(constraints)
	case !ok:
		root.Fail(fmt.Errorf("cannot validate a nil %T without constraints", value))
	case !cascadable(rv.Kind()):
		// Symfony: Cannot validate values of type "%s" automatically. Please provide a constraint.
		root.Fail(fmt.Errorf("cannot validate a value of type %T automatically, provide a constraint", value))
	default:
		root.cascade(value)
	}
	if exec.err != nil {
		return nil, exec.err
	}
	return exec.violations, nil
}

func (v *Validator) propertyName(f reflect.StructField) string {
	if v.namer != nil {
		return v.namer(f)
	}
	return defaultPropertyName(f)
}

// defaultPropertyName names a field after its json tag, like encoding/json.
func defaultPropertyName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag != "-" {
		if name, _, _ := strings.Cut(tag, ","); name != "" {
			return name
		}
		if f.Anonymous {
			t := f.Type
			if t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t.Kind() == reflect.Struct {
				return ""
			}
		}
	}
	return f.Name
}

// maxCascadeDepth bounds the nesting of cascaded values. Cycles through
// pointers are detected exactly; the bound stops the ones that go through
// copied values, such as a map that contains itself.
const maxCascadeDepth = 256

// ErrMaxDepth is the error, wrapped by the one [Validator.Validate] returns,
// when cascading goes deeper than 256 levels of nesting. Either the value
// contains itself through copied values, a programming error, or the input
// is nested that deep: a caller validating decoded input, such as a request
// body, should answer it as a client error.
var ErrMaxDepth = errors.New("maximum nesting depth exceeded while cascading, the value probably contains itself")

// execution is the state shared by all the contexts of one Validate call.
type execution struct {
	ctx        context.Context
	validator  *Validator
	root       any
	violations ViolationList
	err        error
	// active holds the structs being validated, to stop on reference cycles.
	active map[visitKey]struct{}
	depth  int
}

type visitKey struct {
	addr uintptr
	typ  reflect.Type
}

// alive reports whether validation should go on: no failure was recorded and
// the context is not done.
func (e *execution) alive() bool {
	if e.err != nil {
		return false
	}
	if err := e.ctx.Err(); err != nil {
		e.err = fmt.Errorf("validator: %w", err)
		return false
	}
	return true
}
