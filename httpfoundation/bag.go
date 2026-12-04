// Package httpfoundation is the Symfony Go equivalent of the HttpFoundation
// component: an object-oriented layer over the HTTP request and response.
//
// It is built directly on net/http. A [Request] embeds the standard
// *http.Request, so everything the standard library offers stays available,
// and a [Response] is a plain value a controller returns, written to the
// http.ResponseWriter by the kernel.
package httpfoundation

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
)

// ParameterBag holds values of any type by name. It backs
// [Request.Attributes], where the router stores the route parameters.
// Symfony: ParameterBag. It is not safe for concurrent writes.
type ParameterBag struct {
	values map[string]any
}

// NewParameterBag returns a bag holding a copy of values.
func NewParameterBag(values map[string]any) *ParameterBag {
	b := &ParameterBag{values: make(map[string]any, len(values))}
	for k, v := range values {
		b.values[k] = v
	}
	return b
}

// Get returns the value for key, or nil.
func (b *ParameterBag) Get(key string) any { return b.values[key] }

// Has reports whether key is defined, even with a nil value.
func (b *ParameterBag) Has(key string) bool {
	_, ok := b.values[key]
	return ok
}

// Set defines key.
func (b *ParameterBag) Set(key string, value any) { b.values[key] = value }

// Remove deletes key.
func (b *ParameterBag) Remove(key string) { delete(b.values, key) }

// All returns a copy of the values.
func (b *ParameterBag) All() map[string]any {
	out := make(map[string]any, len(b.values))
	for k, v := range b.values {
		out[k] = v
	}
	return out
}

// Keys returns the sorted keys.
func (b *ParameterBag) Keys() []string {
	keys := make([]string, 0, len(b.values))
	for k := range b.values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// String returns the value for key formatted as a string, or "" when it is
// absent or nil.
func (b *ParameterBag) String(key string) string {
	v, ok := b.values[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// Int returns the value for key as an int. It fails when the value is absent
// or is not an integer, so that a controller can answer 404 instead of
// silently working on 0.
func (b *ParameterBag) Int(key string) (int, error) {
	switch v := b.values[key].(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case string:
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, fmt.Errorf("attribute %q is not an integer: %q", key, v)
		}
		return n, nil
	case nil:
		return 0, fmt.Errorf("attribute %q is not defined", key)
	default:
		return 0, fmt.Errorf("attribute %q is a %T, not an integer", key, v)
	}
}

// InputBag gives access to user-provided string values: the query string or
// a submitted form. Symfony: InputBag.
type InputBag struct {
	load   func() url.Values
	values url.Values
}

// NewInputBag returns a bag over values.
func NewInputBag(values url.Values) *InputBag {
	if values == nil {
		values = url.Values{}
	}
	return &InputBag{values: values}
}

func (b *InputBag) all() url.Values {
	if b.load != nil {
		b.values = b.load()
		if b.values == nil {
			b.values = url.Values{}
		}
		b.load = nil
	}
	return b.values
}

// Get returns the first value for key, or "".
func (b *InputBag) Get(key string) string { return b.all().Get(key) }

// GetOr returns the first value for key, or def when the key is absent.
func (b *InputBag) GetOr(key, def string) string {
	if vs, ok := b.all()[key]; ok && len(vs) > 0 {
		return vs[0]
	}
	return def
}

// Has reports whether key was sent.
func (b *InputBag) Has(key string) bool {
	_, ok := b.all()[key]
	return ok
}

// Values returns every value sent for key ("tags[]=a&tags[]=b" style inputs
// use the key "tags[]").
func (b *InputBag) Values(key string) []string { return b.all()[key] }

// Int returns the value for key as an int, or def when it is absent or not
// an integer. Symfony: InputBag::getInt().
func (b *InputBag) Int(key string, def int) int {
	n, err := strconv.Atoi(b.Get(key))
	if err != nil {
		return def
	}
	return n
}

// Bool reports whether the value for key is one of "1", "true", "on", "yes".
// Symfony: InputBag::getBoolean().
func (b *InputBag) Bool(key string) bool {
	switch b.Get(key) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// All returns the underlying values.
func (b *InputBag) All() url.Values { return b.all() }
