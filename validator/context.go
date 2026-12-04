package validator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Context is handed to every constraint. It knows what is being validated and
// collects the violations.
//
// A Context is only valid during the Validate call it was passed to and must
// not be used from another goroutine.
//
// Symfony: ExecutionContextInterface.
type Context struct {
	exec       *execution
	object     any
	path       string
	value      any
	constraint Constraint
	// ref is the addressable location of value when it is known. Cascading
	// into a struct held by value uses it instead of a copy.
	ref reflect.Value
	// loose is set when value was read through an interface (a field or an
	// element of type any, as decoded JSON gives): its type then depends on
	// the input rather than on the program.
	loose bool
}

// Context returns the context.Context given to [Validator.Validate].
func (c *Context) Context() context.Context { return c.exec.ctx }

// Root returns the value given to [Validator.Validate].
func (c *Context) Root() any { return c.exec.root }

// Object returns a pointer to the struct currently being validated, or nil
// when a raw value is validated against explicit constraints. Inside a
// [Callback] registered on a *SignUp it is that *SignUp; when the struct was
// reached by value (map element, struct passed by value) it points to a copy.
func (c *Context) Object() any { return c.object }

// PropertyPath returns the path of the current value from the root, in
// Symfony syntax: "address.city", "tags[2]", and "" for the root.
func (c *Context) PropertyPath() string { return c.path }

// Value returns the value currently being validated.
func (c *Context) Value() any { return c.value }

// AddViolation reports a violation at the current property path. params are
// the message parameters as key/value pairs:
//
//	ctx.AddViolation("This value should be {{ limit }} or less.", "{{ limit }}", "12")
//
// Use [Context.BuildViolation] to set a code, a sub-path or a plural.
func (c *Context) AddViolation(message string, params ...string) {
	if len(params)%2 != 0 {
		c.Fail(errors.New("AddViolation: parameters must be key/value pairs, got an odd number of arguments"))
		return
	}
	b := c.BuildViolation(message)
	for i := 0; i < len(params); i += 2 {
		b.SetParameter(params[i], params[i+1])
	}
	b.Add()
}

// BuildViolation starts a violation at the current property path. Nothing is
// reported until [ViolationBuilder.Add] is called.
//
// Symfony: ExecutionContextInterface::buildViolation().
func (c *Context) BuildViolation(message string) *ViolationBuilder {
	return &ViolationBuilder{ctx: c, message: message, path: c.path, invalidValue: c.value}
}

// Validate validates value against constraints at subPath, relative to the
// current property path: "city" appends ".city", "[2]" appends "[2]" and ""
// keeps the current path. Without constraints it cascades into value, like
// [Valid]. It is the building block of composite constraints.
//
// Symfony: $context->getValidator()->inContext($context)->atPath(...)->validate(...).
func (c *Context) Validate(value any, subPath string, constraints ...Constraint) {
	child := &Context{exec: c.exec, object: c.object, path: joinPath(c.path, subPath), value: value, loose: c.loose}
	if len(constraints) == 0 {
		child.cascade(value)
		return
	}
	child.run(constraints)
}

// Fail aborts the validation with a usage error: [Validator.Validate] returns
// it instead of a violation list. Constraints use it for values of an
// unsupported type and for invalid options. Only the first failure is kept;
// a nil err is ignored.
func (c *Context) Fail(err error) {
	if err == nil || c.exec.err != nil {
		return
	}
	if c.path != "" {
		c.exec.err = fmt.Errorf("validator: at %q: %w", c.path, err)
		return
	}
	c.exec.err = fmt.Errorf("validator: %w", err)
}

// run applies constraints to the current value, in order.
func (c *Context) run(constraints []Constraint) {
	for _, constraint := range constraints {
		if !c.exec.alive() {
			return
		}
		if constraint == nil {
			c.Fail(errors.New("nil constraint"))
			return
		}
		cc := *c
		cc.constraint = constraint
		constraint.Validate(cc.value, &cc)
	}
}

// element validates one element of the current value, found at ref.
func (c *Context) element(ref reflect.Value, subPath string, constraints []Constraint) {
	child := &Context{exec: c.exec, object: c.object, path: joinPath(c.path, subPath), value: ref.Interface()}
	child.loose = c.loose || holdsInterface(ref.Type())
	if ref.CanAddr() {
		child.ref = ref
	}
	child.run(constraints)
}

// holdsInterface reports whether t is an interface, or a pointer to one: the
// dynamic type of the values it holds is not known to the program.
func holdsInterface(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Interface
}

// capture runs fn and returns the violations it reported, without adding them
// to the result.
func (c *Context) capture(fn func()) ViolationList {
	saved := c.exec.violations
	c.exec.violations = nil
	fn()
	captured := c.exec.violations
	c.exec.violations = saved
	return captured
}

// unexpected reports a value of a type the constraint does not support.
// expected describes the supported Go types for the usage error; typ names
// them for the violation, in Symfony's vocabulary.
//
// A value read through an interface has a type chosen by the input, as when
// JSON is decoded into any: it gets the violation Symfony reports for an
// UnexpectedValueException. Any other value has the static type of its field
// or element, so applying the wrong constraint to it is a programming error.
func (c *Context) unexpected(constraint, expected, typ string, value any) {
	if c.loose {
		// Symfony: RecursiveContextualValidator, which sets no code.
		c.BuildViolation("This value should be of type {{ type }}.").
			SetParameter("{{ type }}", typ).
			Add()
		return
	}
	c.Fail(&UnexpectedTypeError{Constraint: constraint, Expected: expected, Value: value})
}

func (c *Context) invalidDefinition(constraint, reason string) {
	c.Fail(&ConstraintDefinitionError{Constraint: constraint, Reason: reason})
}

// cascade validates the structs found in value against their own metadata.
func (c *Context) cascade(value any) {
	rv := reflect.ValueOf(value)
	if rv.IsValid() && rv.Kind() == reflect.Struct && c.ref.IsValid() && c.ref.Type() == rv.Type() {
		rv = c.ref
	}
	c.cascadeValue(rv, true)
}

// cascadeValue walks rv. A value that cannot hold a struct is an error when
// strict, and skipped when it is an element of a collection.
func (c *Context) cascadeValue(rv reflect.Value, strict bool) {
	if !c.exec.alive() {
		return
	}
	for hops := 0; rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface); hops++ {
		if rv.IsNil() || hops >= maxIndirections {
			return
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return
	}

	c.exec.depth++
	defer func() { c.exec.depth-- }()
	if c.exec.depth > maxCascadeDepth {
		c.Fail(ErrMaxDepth)
		return
	}

	switch rv.Kind() {
	case reflect.Struct:
		c.validateStruct(rv)
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			child := &Context{exec: c.exec, object: c.object, path: c.path + "[" + strconv.Itoa(i) + "]"}
			child.cascadeValue(rv.Index(i), false)
		}
	case reflect.Map:
		for _, entry := range sortedEntries(rv) {
			child := &Context{exec: c.exec, object: c.object, path: c.path + "[" + fmt.Sprint(entry.key.Interface()) + "]"}
			child.cascadeValue(entry.value, false)
		}
	default:
		if strict {
			c.unexpected("Valid", "a struct, a pointer to a struct, or a slice, array or map of them", "array", rv.Interface())
		}
	}
}

// validateStruct applies the metadata of the struct rv, if it declares any.
func (c *Context) validateStruct(rv reflect.Value) {
	if !rv.CanInterface() {
		c.Fail(fmt.Errorf("cannot cascade into an unexported %s", rv.Type()))
		return
	}
	if !rv.CanAddr() {
		// Field pointers are resolved against the struct, which must therefore
		// be addressable.
		addressable := reflect.New(rv.Type()).Elem()
		addressable.Set(rv)
		rv = addressable
	}
	ptr := rv.Addr()
	object := ptr.Interface()
	constrained, ok := object.(Constrained)
	if !ok {
		return
	}

	key := visitKey{addr: ptr.Pointer(), typ: rv.Type()}
	if _, busy := c.exec.active[key]; busy {
		return
	}
	c.exec.active[key] = struct{}{}
	defer delete(c.exec.active, key)

	m := &Metadata{target: rv, namer: c.exec.validator.propertyName}
	constrained.Constraints(m)
	if m.err != nil {
		c.Fail(m.err)
		return
	}
	for _, entry := range m.entries {
		child := &Context{exec: c.exec, object: object, path: c.path, value: object}
		if entry.property {
			child.path = joinPath(c.path, entry.path)
			child.value = entry.field.Interface()
			child.ref = entry.field
			child.loose = holdsInterface(entry.field.Type())
		}
		child.run(entry.constraints)
		if c.exec.err != nil {
			return
		}
	}
}

// ViolationBuilder configures a violation before it is reported with Add.
//
// Symfony: ConstraintViolationBuilderInterface.
type ViolationBuilder struct {
	ctx          *Context
	message      string
	params       map[string]string
	code         string
	path         string
	invalidValue any
	plural       int
	hasPlural    bool
	// verbatim skips the translator for a message that is already rendered.
	verbatim bool
}

// SetParameter sets the value of a placeholder of the message, such as
// "{{ limit }}".
func (b *ViolationBuilder) SetParameter(key, value string) *ViolationBuilder {
	if b.params == nil {
		b.params = make(map[string]string)
	}
	b.params[key] = value
	return b
}

// SetCode sets the machine-readable error code of the violation.
func (b *ViolationBuilder) SetCode(code string) *ViolationBuilder {
	b.code = code
	return b
}

// AtPath reports the violation at subPath, relative to the property path of
// the context: "password" appends ".password" and "[2]" appends "[2]".
func (b *ViolationBuilder) AtPath(subPath string) *ViolationBuilder {
	b.path = joinPath(b.ctx.path, subPath)
	return b
}

// SetInvalidValue overrides the invalid value of the violation, which is the
// current value of the context by default.
func (b *ViolationBuilder) SetInvalidValue(value any) *ViolationBuilder {
	b.invalidValue = value
	return b
}

// SetPlural selects the form of a "singular|plural" message from n.
func (b *ViolationBuilder) SetPlural(n int) *ViolationBuilder {
	b.plural = n
	b.hasPlural = true
	return b
}

// Add renders the message and reports the violation.
//
// Symfony: ConstraintViolationBuilderInterface::addViolation().
func (b *ViolationBuilder) Add() {
	exec := b.ctx.exec
	text := b.message
	if translate := exec.validator.translator; translate != nil && !b.verbatim {
		params := make(map[string]string, len(b.params)+1)
		maps.Copy(params, b.params)
		if b.hasPlural {
			params["%count%"] = strconv.Itoa(b.plural)
		}
		text = translate(b.message, params)
	}
	if b.hasPlural {
		text = choosePlural(text, b.plural)
	}
	exec.violations = append(exec.violations, Violation{
		Message:         replaceParameters(text, b.params),
		MessageTemplate: b.message,
		Parameters:      maps.Clone(b.params),
		PropertyPath:    b.path,
		InvalidValue:    b.invalidValue,
		Code:            b.code,
		Constraint:      b.ctx.constraint,
		template:        text,
	})
}

// choosePlural picks a form of a "singular|plural" template with the English
// rule.
func choosePlural(template string, n int) string {
	forms := strings.Split(template, "|")
	if n == 1 {
		return forms[0]
	}
	return forms[len(forms)-1]
}

func replaceParameters(text string, params map[string]string) string {
	if len(params) == 0 {
		return text
	}
	// Longest keys first, so that a key that prefixes another cannot shadow it.
	keys := slices.SortedFunc(maps.Keys(params), func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, 2*len(keys))
	for _, key := range keys {
		if key != "" {
			pairs = append(pairs, key, params[key])
		}
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// joinPath appends sub to base in Symfony property path syntax.
func joinPath(base, sub string) string {
	switch {
	case sub == "":
		return base
	case base == "", strings.HasPrefix(sub, "["):
		return base + sub
	default:
		return base + "." + sub
	}
}
