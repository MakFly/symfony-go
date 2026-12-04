package routing

import "strings"

// Collection is an ordered set of named routes. Symfony: RouteCollection.
type Collection struct {
	routes []*Route
	byName map[string]*Route
	seq    int
}

// NewCollection returns an empty collection.
func NewCollection() *Collection {
	return &Collection{byName: map[string]*Route{}}
}

// Add appends a route. A route with the same name is replaced and moved to
// the end, as in Symfony.
func (c *Collection) Add(route *Route) *Route {
	if _, exists := c.byName[route.Name]; exists {
		c.Remove(route.Name)
	}
	c.seq++
	route.seq = c.seq
	c.routes = append(c.routes, route)
	c.byName[route.Name] = route
	return route
}

// Remove deletes the route with this name, if any.
func (c *Collection) Remove(name string) {
	if _, ok := c.byName[name]; !ok {
		return
	}
	delete(c.byName, name)
	for i, r := range c.routes {
		if r.Name == name {
			c.routes = append(c.routes[:i], c.routes[i+1:]...)
			return
		}
	}
}

// Get returns the route with this name, or nil.
func (c *Collection) Get(name string) *Route { return c.byName[name] }

// All returns the routes in registration order.
func (c *Collection) All() []*Route {
	return append([]*Route(nil), c.routes...)
}

// Len returns the number of routes.
func (c *Collection) Len() int { return len(c.routes) }

// Configurator adds routes to a collection, optionally under a common path
// and name prefix. It is generic over the controller type so the framework
// can make route registration type-safe.
// Symfony: RoutingConfigurator, and the class-level #[Route] attribute for
// the prefixes.
type Configurator[C any] struct {
	collection *Collection
	prefix     string
	namePrefix string
}

// NewConfigurator returns a configurator adding to collection.
func NewConfigurator[C any](collection *Collection) *Configurator[C] {
	return &Configurator[C]{collection: collection}
}

// Add registers a route answering any HTTP method.
// Symfony: #[Route('/path', name: 'name')].
func (c *Configurator[C]) Add(name, path string, controller C) *Route {
	full := c.prefix + "/" + strings.TrimLeft(path, "/")
	if c.prefix != "" && strings.Trim(path, "/") == "" {
		// "/blog" + "/" is "/blog", not "/blog/".
		full = c.prefix
	}
	return c.collection.Add(NewRoute(c.namePrefix+name, full, controller))
}

// Get registers a route answering GET (and HEAD).
func (c *Configurator[C]) Get(name, path string, controller C) *Route {
	return c.Add(name, path, controller).SetMethods("GET")
}

// Post registers a route answering POST.
func (c *Configurator[C]) Post(name, path string, controller C) *Route {
	return c.Add(name, path, controller).SetMethods("POST")
}

// Put registers a route answering PUT.
func (c *Configurator[C]) Put(name, path string, controller C) *Route {
	return c.Add(name, path, controller).SetMethods("PUT")
}

// Patch registers a route answering PATCH.
func (c *Configurator[C]) Patch(name, path string, controller C) *Route {
	return c.Add(name, path, controller).SetMethods("PATCH")
}

// Delete registers a route answering DELETE.
func (c *Configurator[C]) Delete(name, path string, controller C) *Route {
	return c.Add(name, path, controller).SetMethods("DELETE")
}

// Group returns a configurator whose routes get the path prefix and the name
// prefix, in addition to the ones of c.
// Symfony: #[Route('/blog', name: 'blog_')] on a controller class.
func (c *Configurator[C]) Group(pathPrefix, namePrefix string) *Configurator[C] {
	prefix := c.prefix
	if trimmed := strings.Trim(pathPrefix, "/"); trimmed != "" {
		prefix += "/" + trimmed
	}
	return &Configurator[C]{
		collection: c.collection,
		prefix:     prefix,
		namePrefix: c.namePrefix + namePrefix,
	}
}

// Collection returns the collection being configured.
func (c *Configurator[C]) Collection() *Collection { return c.collection }
