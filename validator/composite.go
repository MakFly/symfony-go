package validator

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// All applies Constraints to every element of a slice, array or map. The
// violations are reported at "path[index]" or "path[key]". Null is ignored.
//
// Symfony: Assert\All.
type All struct {
	// Constraints are applied to each element.
	Constraints []Constraint
}

// Validate implements [Constraint].
func (c All) Validate(value any, ctx *Context) {
	rv, ok := indirectValue(value)
	if !ok {
		return
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			ctx.element(rv.Index(i), "["+strconv.Itoa(i)+"]", c.Constraints)
		}
	case reflect.Map:
		for _, entry := range sortedEntries(rv) {
			ctx.element(entry.value, "["+fmt.Sprint(entry.key.Interface())+"]", c.Constraints)
		}
	default:
		ctx.unexpected("All", "a slice, an array or a map", "array", value)
	}
}

// Valid cascades the validation into the value: a struct, or a pointer to a
// struct, that implements [Constrained] is validated against its own
// metadata, and slices, arrays and maps are traversed to validate the structs
// they contain. Nil pointers are skipped, as are structs without metadata. A
// struct that is already being validated higher up (a reference cycle) is
// not validated again.
//
// Symfony: Assert\Valid.
type Valid struct{}

// Validate implements [Constraint].
func (Valid) Validate(value any, ctx *Context) {
	ctx.cascade(value)
}

// AtLeastOneOf requires the value to satisfy at least one of Constraints.
// When none passes, a single violation lists the message of each of them.
//
// Symfony: Assert\AtLeastOneOf.
type AtLeastOneOf struct {
	// Constraints are tried in order until one passes.
	Constraints []Constraint
	// Message overrides "This value should satisfy at least one of the
	// following constraints:".
	Message string
	// MessageCollection overrides the message that stands for an [All]
	// constraint in the list: "Each element of this collection should satisfy
	// its own set of constraints.".
	MessageCollection string
	// HideInternalMessages leaves the messages of the failed constraints out
	// of the violation. Symfony: includeInternalMessages: false.
	HideInternalMessages bool
}

// Validate implements [Constraint].
func (c AtLeastOneOf) Validate(value any, ctx *Context) {
	if len(c.Constraints) == 0 {
		ctx.invalidDefinition("AtLeastOneOf", "Constraints must not be empty")
		return
	}
	// The base message is rendered on its own to have it translated.
	base := ctx.capture(func() {
		ctx.BuildViolation(messageOr(c.Message, "This value should satisfy at least one of the following constraints:")).Add()
	})
	var message strings.Builder
	message.WriteString(base[0].Message)

	for i, constraint := range c.Constraints {
		violations := ctx.capture(func() { ctx.run([]Constraint{constraint}) })
		if !ctx.exec.alive() {
			return
		}
		if len(violations) == 0 {
			return
		}
		if c.HideInternalMessages {
			continue
		}
		internal := violations[len(violations)-1].Message
		switch constraint.(type) {
		case All, *All:
			collection := ctx.capture(func() {
				ctx.BuildViolation(messageOr(c.MessageCollection, "Each element of this collection should satisfy its own set of constraints.")).Add()
			})
			internal = collection[0].Message
		}
		fmt.Fprintf(&message, " [%d] %s", i+1, internal)
	}
	b := ctx.BuildViolation(message.String()).SetCode(CodeAtLeastOneOf)
	b.verbatim = true
	b.Add()
}

// Sequentially applies Constraints in order and stops at the first one that
// reports a violation. Use it to avoid a cascade of messages, or to guard an
// expensive constraint with a cheap one.
//
// Symfony: Assert\Sequentially.
type Sequentially struct {
	// Constraints are applied in order.
	Constraints []Constraint
}

// Validate implements [Constraint].
func (c Sequentially) Validate(value any, ctx *Context) {
	for _, constraint := range c.Constraints {
		before := len(ctx.exec.violations)
		ctx.run([]Constraint{constraint})
		if len(ctx.exec.violations) != before || ctx.exec.err != nil {
			return
		}
	}
}

// Callback runs an arbitrary function as a constraint. Registered with
// [Metadata.Class], it holds the rules that span several fields: the function
// usually closes over the receiver of Constraints, which is also available as
// [Context.Object].
//
//	m.Class(validator.Callback{Func: func(ctx *validator.Context) {
//		if s.EndsAt.Before(s.StartsAt) {
//			ctx.BuildViolation("The end must come after the start.").AtPath("endsAt").Add()
//		}
//	}})
//
// Symfony: Assert\Callback.
type Callback struct {
	// Func reports violations on ctx.
	Func func(ctx *Context)
}

// Validate implements [Constraint].
func (c Callback) Validate(_ any, ctx *Context) {
	if c.Func == nil {
		ctx.invalidDefinition("Callback", "Func must be set")
		return
	}
	c.Func(ctx)
}

// When applies Constraints only if Expression returns true, and Otherwise if
// it returns false.
//
// Symfony: Assert\When, with a closure as expression.
type When struct {
	// Expression decides which constraints apply. It usually closes over the
	// receiver of Constraints, or reads ctx.Object() and ctx.Value().
	Expression func(ctx *Context) bool
	// Constraints are applied when Expression returns true.
	Constraints []Constraint
	// Otherwise are applied when Expression returns false.
	Otherwise []Constraint
}

// Validate implements [Constraint].
func (c When) Validate(_ any, ctx *Context) {
	if c.Expression == nil {
		ctx.invalidDefinition("When", "Expression must be set")
		return
	}
	if c.Expression(ctx) {
		ctx.run(c.Constraints)
		return
	}
	ctx.run(c.Otherwise)
}
