// Package di is the Symfony Go equivalent of the DependencyInjection
// component: a service container with constructor autowiring,
// autoconfiguration, parameters, aliases and tags.
//
// Services are declared by registering their constructor. Arguments are
// autowired from their Go types, exactly like Symfony autowires from PHP type
// hints:
//
//	b := di.NewBuilder()
//	b.SetParameter("app.sender", "noreply@example.com")
//	b.Register(repository.NewPostRepository)               // func(*sql.DB) *PostRepository
//	b.Register(mailer.NewSMTP, di.As[mailer.Mailer]())     // alias an interface to its implementation
//	b.Register(service.NewNewsletter, di.Arg(1, di.Param("app.sender")))
//	c, err := b.Build()                                    // "container compilation"
//	news, err := di.Get[*service.Newsletter](c)
//
// Build validates the whole graph up front — missing services, ambiguous
// interfaces, bad arguments, circular references — and reports every problem
// at once, so a wiring mistake fails at boot (or in lint:container) rather
// than on the first request that needs the service. Services are then
// instantiated lazily, once, and shared.
//
// Build only sees what constructors declare. A constructor or an
// initializer that fetches services from the container by hand can still
// create a cycle; that one is detected when it happens and reported as a
// [CircularReferenceError] naming the cycle, never as a deadlock.
//
// Go has no directory scanning: where Symfony discovers classes under src/,
// Symfony Go lists constructors explicitly in config/services.go.
package di

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
)

var errorType = reflect.TypeFor[error]()

// Tag is a label attached to a service definition. Symfony: service tags.
type Tag struct {
	Name       string
	Attributes map[string]any
}

// Definition describes how one service is built.
type Definition struct {
	id        string
	named     bool
	typ       reflect.Type
	ctor      reflect.Value
	ctorName  string
	instance  reflect.Value
	args      map[int]any
	tags      []Tag
	aliases   []reflect.Type
	priority  int
	inits     []func(c *Container, instance any) error
	origin    string
	seq       int
	deps      []dependency
	resolved  bool
	overrider bool

	// Runtime state. done is the lock-free fast path; the other fields are
	// guarded by the mutex of the container.
	done  atomic.Bool
	state buildState
	owner uint64        // goroutine building the service
	ready chan struct{} // closed when the build is over
	value reflect.Value
	err   error
}

type buildState int

const (
	stateNew buildState = iota
	stateBuilding
	stateDone
)

type depKind int

const (
	depService depKind = iota
	depCollection
	depValue
	depContainer
)

type dependency struct {
	kind    depKind
	def     *Definition   // depService
	defs    []*Definition // depCollection
	value   reflect.Value // depValue
	typ     reflect.Type
	missing bool // trailing variadic left empty
}

type autoconfigRule struct {
	iface reflect.Type
	tags  []Tag
	init  func(c *Container, instance any) error
}

// Builder collects service definitions and parameters, then compiles them
// into a [Container]. Symfony: ContainerBuilder.
//
// A Builder is not safe for concurrent use; build the container from one
// goroutine at boot.
type Builder struct {
	defs       []*Definition
	byID       map[string]*Definition
	params     map[string]any
	aliases    map[reflect.Type]string
	autoconfig []autoconfigRule
	passes     []func(*Builder) error
	seq        int
	built      bool
}

// NewBuilder returns an empty builder.
func NewBuilder() *Builder {
	return &Builder{
		byID:    make(map[string]*Definition),
		params:  make(map[string]any),
		aliases: make(map[reflect.Type]string),
	}
}

// Option customises a service definition.
type Option func(*Definition)

// Named gives the service an explicit id instead of the one derived from its
// type. It lets several services share one Go type; inject a named service
// with Arg(i, di.Ref("id")).
func Named(id string) Option {
	return func(d *Definition) { d.id, d.named = id, true }
}

// As aliases the type I (usually an interface) to this service, so that
// constructors asking for I receive it.
// Symfony: `App\Mailer\MailerInterface: '@App\Mailer\SmtpMailer'`.
func As[I any]() Option {
	t := reflect.TypeFor[I]()
	return func(d *Definition) { d.aliases = append(d.aliases, t) }
}

// WithTag attaches a tag to the service. Tagged services are retrieved with
// [Tagged].
func WithTag(name string, attributes ...map[string]any) Option {
	return func(d *Definition) {
		tag := Tag{Name: name}
		if len(attributes) > 0 {
			tag.Attributes = attributes[0]
		}
		d.addTag(tag)
	}
}

// Priority orders the service among the others when it is injected as part
// of a collection ([]Interface argument, [All], [Tagged]): higher first.
func Priority(p int) Option {
	return func(d *Definition) { d.priority = p }
}

// Arg overrides the autowiring of the constructor argument at the given
// zero-based index. The value is either a literal assignable to the argument
// type, a service reference ([Ref]) or a parameter reference ([Param]).
// Symfony: the `arguments:` / `bind:` keys of a service definition.
func Arg(index int, value any) Option {
	return func(d *Definition) {
		if d.args == nil {
			d.args = make(map[int]any)
		}
		d.args[index] = value
	}
}

// Ref references a service by id in [Arg]. Symfony: '@service_id'.
type Ref string

// Param references a container parameter in [Arg]. Symfony: '%name%'.
// A trailing variadic argument is bound with a slice.
type Param string

func (d *Definition) addTag(tag Tag) {
	for _, t := range d.tags {
		if t.Name == tag.Name {
			return
		}
	}
	d.tags = append(d.tags, tag)
}

// Register declares a service built by constructor, a function of the form
//
//	func(dep1 T1, dep2 T2, ...) S
//	func(dep1 T1, dep2 T2, ...) (S, error)
//
// S is the service type. Each argument is resolved, in this order, from: an
// [Arg] override; the container itself (*di.Container); the service
// registered for exactly that type; an alias ([As], [Alias]); for an
// interface, the single service implementing it; for a slice of an interface
// type, every service implementing the element type. A trailing variadic
// argument is left empty unless overridden.
//
// Registering a second unnamed service of the same type replaces the first,
// which is how a bundle default is overridden by the application.
//
// Register panics if constructor is not such a function: that is a
// programming error, caught the first time the program starts.
func (b *Builder) Register(constructor any, opts ...Option) *Builder {
	v := reflect.ValueOf(constructor)
	if !v.IsValid() || v.Kind() != reflect.Func || v.IsNil() {
		panic(fmt.Sprintf("di: Register expects a constructor function, got %T", constructor))
	}
	t := v.Type()
	if t.NumOut() < 1 || t.NumOut() > 2 || (t.NumOut() == 2 && t.Out(1) != errorType) || t.Out(0) == errorType {
		panic(fmt.Sprintf("di: constructor %s must return (Service) or (Service, error), got %s", funcName(v), t))
	}
	d := &Definition{
		typ:      t.Out(0),
		ctor:     v,
		ctorName: funcName(v),
		origin:   caller(),
	}
	b.add(d, opts)
	return b
}

// Set declares an already built service. Its type is the dynamic type of
// instance; combine with [As] to expose it under an interface.
func (b *Builder) Set(instance any, opts ...Option) *Builder {
	v := reflect.ValueOf(instance)
	if !v.IsValid() {
		panic("di: Set called with a nil instance")
	}
	d := &Definition{typ: v.Type(), instance: v, origin: caller()}
	b.add(d, opts)
	return b
}

func (b *Builder) add(d *Definition, opts []Option) {
	if b.built {
		panic("di: the container is already built; register services before Build")
	}
	for _, o := range opts {
		o(d)
	}
	if d.id == "" {
		d.id = TypeID(d.typ)
	}
	b.seq++
	d.seq = b.seq
	if prev, ok := b.byID[d.id]; ok {
		// Later definition wins, in place, like Symfony's config override.
		d.overrider = true
		for i, existing := range b.defs {
			if existing == prev {
				b.defs[i] = d
				break
			}
		}
	} else {
		b.defs = append(b.defs, d)
	}
	b.byID[d.id] = d
	for _, alias := range d.aliases {
		b.aliases[alias] = d.id
	}
}

// Alias makes constructors asking for I receive the service registered for
// the type T. Symfony: service aliases.
func Alias[I, T any](b *Builder) {
	b.aliases[reflect.TypeFor[I]()] = TypeID(reflect.TypeFor[T]())
}

// AliasID makes constructors asking for I receive the service with this id.
func AliasID[I any](b *Builder, id string) {
	b.aliases[reflect.TypeFor[I]()] = id
}

// Autoconfigure tags every service whose type implements (or is) I.
// Symfony: registerForAutoconfiguration() / `_instanceof` — it is what lets a
// service become an event subscriber or a console command just by
// implementing the interface.
func Autoconfigure[I any](b *Builder, tags ...string) {
	rule := autoconfigRule{iface: reflect.TypeFor[I]()}
	for _, name := range tags {
		rule.tags = append(rule.tags, Tag{Name: name})
	}
	b.autoconfig = append(b.autoconfig, rule)
}

// AutoconfigureInit runs init on every service whose type implements (or is)
// I, right after it is constructed. Symfony: `calls:` configured through
// `_instanceof` (how AbstractController gets its container).
func AutoconfigureInit[I any](b *Builder, init func(c *Container, service I) error) {
	b.autoconfig = append(b.autoconfig, autoconfigRule{
		iface: reflect.TypeFor[I](),
		init: func(c *Container, instance any) error {
			return init(c, instance.(I))
		},
	})
}

// AddCompilerPass registers a function run by Build before the graph is
// validated. It may register or tag services. Symfony: CompilerPassInterface.
func (b *Builder) AddCompilerPass(pass func(*Builder) error) *Builder {
	b.passes = append(b.passes, pass)
	return b
}

// SetParameter defines a container parameter. Symfony: `parameters:`.
func (b *Builder) SetParameter(name string, value any) *Builder {
	b.params[name] = value
	return b
}

// Parameter returns a parameter defined so far.
func (b *Builder) Parameter(name string) (any, bool) {
	v, ok := b.params[name]
	return v, ok
}

// Has reports whether a service with this id is registered so far.
func (b *Builder) Has(id string) bool {
	_, ok := b.byID[id]
	return ok
}

// HasType reports whether an unnamed service of type T is registered so far.
func HasType[T any](b *Builder) bool {
	return b.Has(TypeID(reflect.TypeFor[T]()))
}

// TaggedIDs returns the ids of the services carrying the tag so far, for
// compiler passes.
func (b *Builder) TaggedIDs(tag string) []string {
	var ids []string
	for _, d := range b.defs {
		if d.hasTag(tag) {
			ids = append(ids, d.id)
		}
	}
	return ids
}

func (d *Definition) hasTag(name string) bool {
	for _, t := range d.tags {
		if t.Name == name {
			return true
		}
	}
	return false
}

// Build validates the definitions and returns the container.
// Symfony: ContainerBuilder::compile(). All the problems found are reported
// together, joined in one error.
func (b *Builder) Build() (*Container, error) {
	if b.built {
		return nil, errors.New("di: Build called twice on the same builder")
	}

	b.applyAutoconfiguration()
	for _, pass := range b.passes {
		if err := pass(b); err != nil {
			return nil, fmt.Errorf("di: compiler pass failed: %w", err)
		}
	}
	// Passes may have registered services: autoconfigure those too.
	b.applyAutoconfiguration()
	b.built = true

	c := &Container{
		defs:    b.defs,
		byID:    b.byID,
		params:  b.params,
		aliases: b.aliases,
		stacks:  map[uint64][]*Definition{},
		waiting: map[uint64]*Definition{},
	}

	var errs []error
	for t, id := range b.aliases {
		target, ok := b.byID[id]
		if !ok {
			errs = append(errs, fmt.Errorf("alias %q points to the service %q, which is not registered", TypeID(t), id))
			continue
		}
		if !assignable(target.typ, t) {
			errs = append(errs, fmt.Errorf("alias %q points to the service %q, whose type %q is not assignable to it", TypeID(t), id, TypeID(target.typ)))
		}
	}
	for _, d := range b.defs {
		errs = append(errs, c.resolveDefinition(d)...)
	}
	if len(errs) == 0 {
		if cycle := c.findCycle(); cycle != nil {
			errs = append(errs, fmt.Errorf("circular reference detected: %s", strings.Join(cycle, " -> ")))
		}
	}
	if len(errs) > 0 {
		return nil, &BuildError{Errors: errs}
	}
	return c, nil
}

func (b *Builder) applyAutoconfiguration() {
	for _, d := range b.defs {
		if d.resolved {
			continue
		}
		d.resolved = true
		for _, rule := range b.autoconfig {
			if !assignable(d.typ, rule.iface) {
				continue
			}
			for _, tag := range rule.tags {
				d.addTag(tag)
			}
			if rule.init != nil {
				d.inits = append(d.inits, rule.init)
			}
		}
	}
}

// BuildError lists everything wrong with the service definitions.
type BuildError struct {
	Errors []error
}

func (e *BuildError) Error() string {
	if len(e.Errors) == 1 {
		return "di: " + e.Errors[0].Error()
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "di: the container has %d errors:", len(e.Errors))
	for _, err := range e.Errors {
		sb.WriteString("\n  - ")
		sb.WriteString(err.Error())
	}
	return sb.String()
}

// Unwrap exposes the individual errors to errors.Is / errors.As.
func (e *BuildError) Unwrap() []error { return e.Errors }

func (c *Container) resolveDefinition(d *Definition) []error {
	if !d.ctor.IsValid() {
		if len(d.args) > 0 {
			return []error{fmt.Errorf("service %q is a pre-built instance and cannot take arguments", d.id)}
		}
		return nil
	}
	var errs []error
	t := d.ctor.Type()
	n := t.NumIn()
	for index := range d.args {
		if index < 0 || index >= n {
			errs = append(errs, fmt.Errorf("service %q: di.Arg(%d, ...) is out of range, %s() has %d argument(s)", d.id, index, d.ctorName, n))
		}
	}
	d.deps = make([]dependency, n)
	for i := 0; i < n; i++ {
		pt := t.In(i)
		variadic := t.IsVariadic() && i == n-1
		dep, err := c.resolveArgument(d, i, pt, variadic)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot autowire service %q: argument #%d of %s() %w", d.id, i, d.ctorName, err))
			continue
		}
		d.deps[i] = dep
	}
	return errs
}

func (c *Container) resolveArgument(d *Definition, index int, pt reflect.Type, variadic bool) (dependency, error) {
	if override, ok := d.args[index]; ok {
		return c.resolveOverride(override, pt)
	}
	if variadic {
		return dependency{kind: depValue, missing: true, typ: pt}, nil
	}
	if pt == reflect.TypeFor[*Container]() {
		return dependency{kind: depContainer}, nil
	}
	target, err := c.lookupType(pt)
	if err != nil {
		return dependency{}, err
	}
	if target != nil {
		return dependency{kind: depService, def: target}, nil
	}
	if pt.Kind() == reflect.Slice && pt.Elem().Kind() == reflect.Interface {
		return dependency{kind: depCollection, defs: c.implementers(pt.Elem()), typ: pt}, nil
	}
	hint := "register its constructor in config/services.go"
	if pt.Kind() == reflect.Interface {
		hint = "register a service implementing it"
	} else if isScalar(pt) {
		hint = "scalar arguments cannot be autowired: bind it with di.Arg"
	}
	return dependency{}, fmt.Errorf("has type %q but no such service exists; %s", TypeID(pt), hint)
}

func (c *Container) resolveOverride(override any, pt reflect.Type) (dependency, error) {
	switch o := override.(type) {
	case Ref:
		target, ok := c.byID[string(o)]
		if !ok {
			return dependency{}, fmt.Errorf("references the service %q, which is not registered", string(o))
		}
		if !assignable(target.typ, pt) {
			return dependency{}, fmt.Errorf("references the service %q of type %q, which is not assignable to %q", string(o), TypeID(target.typ), TypeID(pt))
		}
		return dependency{kind: depService, def: target}, nil
	case Param:
		value, ok := c.params[string(o)]
		if !ok {
			return dependency{}, fmt.Errorf("references the parameter %q, which does not exist", string(o))
		}
		v, err := convert(value, pt)
		if err != nil {
			return dependency{}, fmt.Errorf("references the parameter %q: %w", string(o), err)
		}
		return dependency{kind: depValue, value: v, typ: pt}, nil
	default:
		v, err := convert(override, pt)
		if err != nil {
			return dependency{}, err
		}
		return dependency{kind: depValue, value: v, typ: pt}, nil
	}
}

// lookupType finds the service to inject for the type t, or nil when there
// is none. Ambiguity is an error.
func (c *Container) lookupType(t reflect.Type) (*Definition, error) {
	if id, ok := c.aliases[t]; ok {
		if d, ok := c.byID[id]; ok {
			return d, nil
		}
		return nil, fmt.Errorf("has type %q, aliased to the missing service %q", TypeID(t), id)
	}
	var exact []*Definition
	for _, d := range c.defs {
		if d.typ == t {
			exact = append(exact, d)
		}
	}
	if chosen, err := pick(t, exact); chosen != nil || err != nil {
		return chosen, err
	}
	if t.Kind() != reflect.Interface {
		return nil, nil
	}
	// An empty interface is implemented by everything: never autowire it.
	if t.NumMethod() == 0 {
		return nil, nil
	}
	impls := c.implementers(t)
	switch len(impls) {
	case 0:
		return nil, nil
	case 1:
		return impls[0], nil
	default:
		return nil, ambiguous(t, impls)
	}
}

func pick(t reflect.Type, candidates []*Definition) (*Definition, error) {
	switch len(candidates) {
	case 0:
		return nil, nil
	case 1:
		return candidates[0], nil
	}
	var unnamed []*Definition
	for _, d := range candidates {
		if !d.named {
			unnamed = append(unnamed, d)
		}
	}
	if len(unnamed) == 1 {
		return unnamed[0], nil
	}
	return nil, ambiguous(t, candidates)
}

func ambiguous(t reflect.Type, candidates []*Definition) error {
	ids := make([]string, len(candidates))
	for i, d := range candidates {
		ids[i] = fmt.Sprintf("%q", d.id)
	}
	return fmt.Errorf("has type %q but several services match: %s; choose one with di.As, di.Alias or di.Arg(i, di.Ref(id))", TypeID(t), strings.Join(ids, ", "))
}

// implementers returns the services assignable to t, by descending priority
// then registration order.
func (c *Container) implementers(t reflect.Type) []*Definition {
	var out []*Definition
	for _, d := range c.defs {
		if assignable(d.typ, t) {
			out = append(out, d)
		}
	}
	sortDefinitions(out)
	return out
}

func sortDefinitions(defs []*Definition) {
	sort.SliceStable(defs, func(i, j int) bool {
		if defs[i].priority != defs[j].priority {
			return defs[i].priority > defs[j].priority
		}
		return defs[i].seq < defs[j].seq
	})
}

func (c *Container) findCycle() []string {
	const (
		white = iota
		grey
		black
	)
	state := make(map[*Definition]int, len(c.defs))
	var path []*Definition
	var cycle []string

	var visit func(d *Definition) bool
	visit = func(d *Definition) bool {
		state[d] = grey
		path = append(path, d)
		for _, dep := range d.deps {
			var targets []*Definition
			switch dep.kind {
			case depService:
				targets = []*Definition{dep.def}
			case depCollection:
				targets = dep.defs
			}
			for _, target := range targets {
				switch state[target] {
				case grey:
					start := 0
					for i, p := range path {
						if p == target {
							start = i
							break
						}
					}
					for _, p := range path[start:] {
						cycle = append(cycle, p.id)
					}
					cycle = append(cycle, target.id)
					return true
				case white:
					if visit(target) {
						return true
					}
				}
			}
		}
		path = path[:len(path)-1]
		state[d] = black
		return false
	}
	for _, d := range c.defs {
		if state[d] == white && visit(d) {
			return cycle
		}
	}
	return nil
}

func assignable(from, to reflect.Type) bool {
	if from == to {
		return true
	}
	if to.Kind() == reflect.Interface {
		return from.Implements(to)
	}
	return false
}

func isScalar(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func convert(value any, to reflect.Type) (reflect.Value, error) {
	if value == nil {
		switch to.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
			return reflect.Zero(to), nil
		}
		return reflect.Value{}, fmt.Errorf("is bound to nil, which is not a valid %q", TypeID(to))
	}
	v := reflect.ValueOf(value)
	if v.Type().AssignableTo(to) {
		return v, nil
	}
	// Allow a string for a named string type, an int for a time.Duration…
	// but never a silent numeric <-> string conversion.
	if v.Type().ConvertibleTo(to) && v.Kind() == to.Kind() {
		return v.Convert(to), nil
	}
	return reflect.Value{}, fmt.Errorf("is bound to a value of type %q, which is not assignable to %q", TypeID(v.Type()), TypeID(to))
}

// TypeID returns the service id derived from a Go type: its name qualified
// by the full package path, e.g. "*app/src/controller.BlogController".
// Symfony: the fully qualified class name used as service id.
func TypeID(t reflect.Type) string {
	if t == nil {
		return "nil"
	}
	prefix := ""
	base := t
	for base.Kind() == reflect.Pointer && base.Name() == "" {
		prefix += "*"
		base = base.Elem()
	}
	if base.Name() != "" && base.PkgPath() != "" {
		return prefix + base.PkgPath() + "." + base.Name()
	}
	return t.String()
}

func funcName(v reflect.Value) string {
	f := runtime.FuncForPC(v.Pointer())
	if f == nil {
		return "func"
	}
	name := strings.TrimSuffix(f.Name(), "-fm")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// caller returns the file:line that called Register/Set, for debug output.
func caller() string {
	_, file, line, ok := runtime.Caller(2)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d", file, line)
}
