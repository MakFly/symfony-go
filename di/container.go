package di

import (
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Container holds the compiled services. It is safe for concurrent use.
// Symfony: ContainerInterface.
//
// Prefer constructor injection; fetching from the container directly is for
// framework glue, entry points and tests.
type Container struct {
	defs    []*Definition
	byID    map[string]*Definition
	params  map[string]any
	aliases map[reflect.Type]string

	// mu guards the build state of the definitions and the two maps below.
	// It is never held while a constructor or an initializer runs.
	mu      sync.Mutex
	stacks  map[uint64][]*Definition // services being built, per goroutine
	waiting map[uint64]*Definition   // service each blocked goroutine waits for
}

// CircularReferenceError is returned when building a service requires the
// service itself. Path lists the service ids of the cycle, the first one
// repeated at the end. Symfony: ServiceCircularReferenceException.
//
// Cycles between constructor arguments are found by Build. This error is
// for the ones Build cannot see: a constructor or an initializer fetching
// services from the container while it runs.
type CircularReferenceError struct {
	Path []string
}

func (e *CircularReferenceError) Error() string {
	return "di: circular reference detected: " + strings.Join(e.Path, " -> ") +
		"; a constructor or an initializer fetches from the container a service that needs the one being built"
}

// Get returns the service of type T: the one registered for exactly T, the
// one aliased to T, or the single service implementing the interface T.
func Get[T any](c *Container) (T, error) {
	var zero T
	t := reflect.TypeFor[T]()
	if t == reflect.TypeFor[*Container]() {
		return any(c).(T), nil
	}
	d, err := c.lookupType(t)
	if err != nil {
		return zero, fmt.Errorf("di: cannot get the service: it %w", err)
	}
	if d == nil {
		return zero, &NotFoundError{ID: TypeID(t)}
	}
	return instance[T](c, d)
}

// MustGet is like [Get] but panics on error. Use it where a missing service
// is a wiring bug that Build would already have reported.
func MustGet[T any](c *Container) T {
	v, err := Get[T](c)
	if err != nil {
		panic(err)
	}
	return v
}

// GetNamed returns the service registered under id, as a T.
func GetNamed[T any](c *Container, id string) (T, error) {
	var zero T
	d, ok := c.byID[id]
	if !ok {
		return zero, &NotFoundError{ID: id}
	}
	if !assignable(d.typ, reflect.TypeFor[T]()) {
		return zero, fmt.Errorf("di: service %q has type %q, which is not a %q", id, TypeID(d.typ), TypeID(reflect.TypeFor[T]()))
	}
	return instance[T](c, d)
}

// All returns every service implementing (or being) T, by descending
// priority then registration order.
func All[T any](c *Container) ([]T, error) {
	return instances[T](c, c.implementers(reflect.TypeFor[T]()))
}

// Tagged returns the services carrying the tag, as Ts, by descending priority
// then registration order. Symfony: tagged iterators.
func Tagged[T any](c *Container, tag string) ([]T, error) {
	t := reflect.TypeFor[T]()
	var defs []*Definition
	for _, d := range c.defs {
		if !d.hasTag(tag) {
			continue
		}
		if !assignable(d.typ, t) {
			return nil, fmt.Errorf("di: service %q is tagged %q but its type %q is not a %q", d.id, tag, TypeID(d.typ), TypeID(t))
		}
		defs = append(defs, d)
	}
	sortDefinitions(defs)
	return instances[T](c, defs)
}

// Replace substitutes the service that would be injected for T with
// instance, as long as it has not been instantiated yet. It exists for
// tests, to swap a collaborator for a double after the kernel has booted.
// Symfony: static::getContainer()->set().
func Replace[T any](c *Container, instance T) error {
	t := reflect.TypeFor[T]()
	d, err := c.lookupType(t)
	if err != nil {
		return fmt.Errorf("di: cannot replace the service: it %w", err)
	}
	if d == nil {
		return &NotFoundError{ID: TypeID(t)}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d.state != stateNew {
		return fmt.Errorf("di: service %q is already initialized and cannot be replaced", d.id)
	}
	d.value = reflect.ValueOf(&instance).Elem()
	d.state = stateDone
	d.done.Store(true)
	return nil
}

// GetParameter returns the parameter name as a T.
func GetParameter[T any](c *Container, name string) (T, error) {
	var zero T
	raw, ok := c.params[name]
	if !ok {
		return zero, fmt.Errorf("di: the parameter %q does not exist", name)
	}
	v, ok := raw.(T)
	if !ok {
		return zero, fmt.Errorf("di: the parameter %q has type %T, not %s", name, raw, reflect.TypeFor[T]())
	}
	return v, nil
}

// Parameter returns the raw value of a parameter.
func (c *Container) Parameter(name string) (any, bool) {
	v, ok := c.params[name]
	return v, ok
}

// Parameters returns a copy of every parameter.
func (c *Container) Parameters() map[string]any {
	out := make(map[string]any, len(c.params))
	for k, v := range c.params {
		out[k] = v
	}
	return out
}

// Has reports whether a service with this id exists.
func (c *Container) Has(id string) bool {
	_, ok := c.byID[id]
	return ok
}

// NotFoundError is returned when a requested service does not exist.
// Symfony: ServiceNotFoundException.
type NotFoundError struct {
	ID string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("di: the service %q does not exist; register its constructor in config/services.go", e.ID)
}

// Info describes a service definition, for debug:container.
type Info struct {
	ID          string
	Type        string
	Constructor string // empty for a pre-built instance
	Tags        []Tag
	Aliases     []string // types aliased to this service
	Origin      string   // file:line of the registration
	Initialized bool
}

// Definitions describes every service, sorted by id.
func (c *Container) Definitions() []Info {
	aliases := make(map[string][]string)
	for t, id := range c.aliases {
		aliases[id] = append(aliases[id], TypeID(t))
	}
	out := make([]Info, 0, len(c.defs))
	for _, d := range c.defs {
		sort.Strings(aliases[d.id])
		out = append(out, Info{
			ID:          d.id,
			Type:        TypeID(d.typ),
			Constructor: d.ctorName,
			Tags:        append([]Tag(nil), d.tags...),
			Aliases:     aliases[d.id],
			Origin:      d.origin,
			Initialized: d.done.Load(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func instances[T any](c *Container, defs []*Definition) ([]T, error) {
	out := make([]T, 0, len(defs))
	for _, d := range defs {
		v, err := instance[T](c, d)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func instance[T any](c *Container, d *Definition) (T, error) {
	var zero T
	v, err := c.instantiate(d)
	if err != nil {
		return zero, err
	}
	out, ok := v.Interface().(T)
	if !ok {
		return zero, fmt.Errorf("di: service %q holds a %s, which is not a %s", d.id, v.Type(), reflect.TypeFor[T]())
	}
	return out, nil
}

// instantiate returns the service, building it on first use. Exactly one
// goroutine builds a given service; the others wait for it.
//
// Two situations would otherwise block forever, and are reported as a
// CircularReferenceError instead: the goroutine building a service asking
// for that same service again (through the container, from a constructor or
// an initializer), and goroutines waiting for each other's services.
func (c *Container) instantiate(d *Definition) (reflect.Value, error) {
	if d.done.Load() {
		return d.value, d.err
	}
	g := goroutineID()

	c.mu.Lock()
	switch d.state {
	case stateDone:
		c.mu.Unlock()
		return d.value, d.err
	case stateBuilding:
		if d.owner == g && g != 0 {
			err := &CircularReferenceError{Path: c.reentrantPath(g, d)}
			c.mu.Unlock()
			return reflect.Value{}, err
		}
		c.waiting[g] = d
		if path := c.deadlockPath(g); path != nil {
			delete(c.waiting, g)
			c.mu.Unlock()
			return reflect.Value{}, &CircularReferenceError{Path: path}
		}
		ready := d.ready
		c.mu.Unlock()
		<-ready
		c.mu.Lock()
		delete(c.waiting, g)
		c.mu.Unlock()
		return d.value, d.err
	}
	d.state = stateBuilding
	d.owner = g
	d.ready = make(chan struct{})
	c.stacks[g] = append(c.stacks[g], d)
	c.mu.Unlock()

	value, err := c.build(d)

	c.mu.Lock()
	if stack := c.stacks[g]; len(stack) <= 1 {
		delete(c.stacks, g)
	} else {
		c.stacks[g] = stack[:len(stack)-1]
	}
	d.value, d.err = value, err
	d.state = stateDone
	d.done.Store(true)
	close(d.ready)
	c.mu.Unlock()
	return value, err
}

// reentrantPath is the cycle met by goroutine g asking for d while it is
// itself building d. The caller holds the mutex.
func (c *Container) reentrantPath(g uint64, d *Definition) []string {
	stack := c.stacks[g]
	start := 0
	for i, building := range stack {
		if building == d {
			start = i
			break
		}
	}
	path := make([]string, 0, len(stack)-start+1)
	for _, building := range stack[start:] {
		path = append(path, building.id)
	}
	return append(path, d.id)
}

// deadlockPath follows who waits for whom, starting from goroutine g, and
// returns the cycle when the chain comes back to g. The caller holds the
// mutex.
func (c *Container) deadlockPath(g uint64) []string {
	var path []string
	current := g
	for range len(c.waiting) + 1 {
		wanted := c.waiting[current]
		if wanted == nil || wanted.state != stateBuilding {
			return nil
		}
		path = append(path, wanted.id)
		if wanted.owner == g {
			return append(path, path[0])
		}
		current = wanted.owner
	}
	return nil
}

// goroutineID identifies the calling goroutine, to tell a goroutine asking
// again for the service it is building from another goroutine that simply
// has to wait. Go deliberately offers no API for this; the id is read from
// the header of the stack trace ("goroutine 42 [running]:"), on the slow
// path only — once a service is built it is never called again for it.
// It returns 0 if the header cannot be parsed, in which case reentrancy is
// not detected (waiting between goroutines still is).
func goroutineID() uint64 {
	var buf [64]byte
	header := buf[:runtime.Stack(buf[:], false)]
	const prefix = "goroutine "
	if len(header) < len(prefix) || string(header[:len(prefix)]) != prefix {
		return 0
	}
	var id uint64
	for _, c := range header[len(prefix):] {
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + uint64(c-'0')
	}
	return id
}

// build constructs the service and runs its initializers. A panic becomes
// an error.
func (c *Container) build(d *Definition) (value reflect.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			value, err = reflect.Value{}, fmt.Errorf("di: service %q: constructor %s() panicked: %v", d.id, d.ctorName, r)
		}
	}()
	if d.instance.IsValid() {
		value = d.instance
	} else if value, err = c.construct(d); err != nil {
		return reflect.Value{}, err
	}
	for _, init := range d.inits {
		if err := init(c, value.Interface()); err != nil {
			return reflect.Value{}, fmt.Errorf("di: service %q: initialization failed: %w", d.id, err)
		}
	}
	return value, nil
}

func (c *Container) construct(d *Definition) (reflect.Value, error) {
	t := d.ctor.Type()
	args := make([]reflect.Value, len(d.deps))
	for i, dep := range d.deps {
		switch dep.kind {
		case depContainer:
			args[i] = reflect.ValueOf(c)
		case depValue:
			if dep.missing {
				args[i] = reflect.Zero(dep.typ)
			} else {
				args[i] = dep.value
			}
		case depService:
			v, err := c.instantiate(dep.def)
			if err != nil {
				return reflect.Value{}, fmt.Errorf("di: service %q: cannot build argument #%d: %w", d.id, i, err)
			}
			args[i] = v
		case depCollection:
			slice := reflect.MakeSlice(dep.typ, 0, len(dep.defs))
			for _, item := range dep.defs {
				v, err := c.instantiate(item)
				if err != nil {
					return reflect.Value{}, fmt.Errorf("di: service %q: cannot build argument #%d: %w", d.id, i, err)
				}
				slice = reflect.Append(slice, v)
			}
			args[i] = slice
		}
	}
	var out []reflect.Value
	if t.IsVariadic() {
		out = d.ctor.CallSlice(args)
	} else {
		out = d.ctor.Call(args)
	}
	if len(out) == 2 && !out[1].IsNil() {
		return reflect.Value{}, fmt.Errorf("di: service %q: %s() failed: %w", d.id, d.ctorName, out[1].Interface().(error))
	}
	return out[0], nil
}
