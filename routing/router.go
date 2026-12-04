package routing

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// RequestContext is what the router needs to know about a request.
// Symfony: RequestContext.
type RequestContext struct {
	Method string // "GET"
	Scheme string // "http" or "https"
	Host   string // host with its port when it is not the default one
	Path   string // decoded path, starting with "/"
}

// Match is the result of a successful match.
type Match struct {
	Route *Route
	// Params holds the route defaults overlaid with the values of the
	// variables found in the path and host.
	Params map[string]any
	// Redirect, when not empty, is the URL the client must be redirected
	// to (permanently) instead of running the controller: the same path
	// with or without its trailing slash, or the same URL under the scheme
	// the route requires.
	Redirect string
}

// ErrNotFound is returned when no route matches the path.
// Symfony: ResourceNotFoundException.
var ErrNotFound = errors.New("no route found")

// MethodNotAllowedError is returned when routes match the path but none
// allows the request method. Symfony: MethodNotAllowedException.
type MethodNotAllowedError struct {
	Allowed []string
}

func (e *MethodNotAllowedError) Error() string {
	return fmt.Sprintf("method not allowed (allow: %s)", strings.Join(e.Allowed, ", "))
}

// RouteNotFoundError is returned when generating a URL for an unknown route.
// Symfony: RouteNotFoundException.
type RouteNotFoundError struct {
	Name string
}

func (e *RouteNotFoundError) Error() string {
	return fmt.Sprintf("unable to generate a URL for the named route %q as such route does not exist", e.Name)
}

// MissingParametersError is returned when generating a URL without a value
// for a mandatory variable. Symfony: MissingMandatoryParametersException.
type MissingParametersError struct {
	Route   string
	Missing []string
}

func (e *MissingParametersError) Error() string {
	return fmt.Sprintf("some mandatory parameters are missing (%q) to generate a URL for route %q", strings.Join(e.Missing, `", "`), e.Route)
}

// InvalidParameterError is returned when a value given to generate a URL
// does not satisfy the variable requirement.
// Symfony: InvalidParameterException.
type InvalidParameterError struct {
	Route, Parameter, Requirement, Value string
}

func (e *InvalidParameterError) Error() string {
	return fmt.Sprintf("parameter %q for route %q must match %q (%q given) to generate a corresponding URL", e.Parameter, e.Route, e.Requirement, e.Value)
}

// ReferenceType selects the kind of URL to generate.
type ReferenceType int

const (
	// AbsolutePath generates "/blog/hello". Symfony: ABSOLUTE_PATH.
	AbsolutePath ReferenceType = iota
	// AbsoluteURL generates "https://example.com/blog/hello".
	AbsoluteURL
	// NetworkPath generates "//example.com/blog/hello".
	NetworkPath
)

// Params are the values used to generate a URL. Values are formatted with
// fmt.Sprint. Parameters that are not route variables go to the query
// string; "_fragment" becomes the URL fragment.
type Params map[string]any

// Router matches requests and generates URLs. It is safe for concurrent
// use. Symfony: Router (UrlMatcher + UrlGenerator).
type Router struct {
	mu         sync.RWMutex
	collection *Collection
	ordered    []*Route
	static     map[string][]int // exact path -> indexes in ordered
	dynamic    []int
	defaultCtx RequestContext
}

// NewRouter compiles every route of the collection. A badly formed route
// (invalid requirement, duplicated variable) is an error here, at boot,
// rather than on the first request.
func NewRouter(collection *Collection) (*Router, error) {
	r := &Router{
		collection: NewCollection(),
		static:     map[string][]int{},
		defaultCtx: RequestContext{Method: "GET", Scheme: "http", Host: "localhost", Path: "/"},
	}
	if err := r.Load(collection); err != nil {
		return nil, err
	}
	return r, nil
}

// Load replaces the routes of the router. The framework creates the router
// empty, so that services can depend on it, then loads the routes declared
// by the controllers once the container is built. When the collection has an
// invalid route the router keeps its previous routes and every problem is
// reported.
func (r *Router) Load(collection *Collection) error {
	ordered := collection.All()
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Priority != ordered[j].Priority {
			return ordered[i].Priority > ordered[j].Priority
		}
		return ordered[i].seq < ordered[j].seq
	})
	static := map[string][]int{}
	var dynamic []int
	var errs []error
	for i, route := range ordered {
		c, err := route.compile()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if c.static {
			static[route.Path] = append(static[route.Path], i)
		} else {
			dynamic = append(dynamic, i)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collection, r.ordered, r.static, r.dynamic = collection, ordered, static, dynamic
	return nil
}

// SetDefaultContext sets the scheme and host used to generate absolute URLs
// outside of a request (console commands, queued messages).
// Symfony: framework.router.default_uri.
func (r *Router) SetDefaultContext(ctx RequestContext) {
	if ctx.Scheme == "" {
		ctx.Scheme = "http"
	}
	if ctx.Host == "" {
		ctx.Host = "localhost"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaultCtx = ctx
}

// DefaultContext returns the context used outside of a request.
func (r *Router) DefaultContext() RequestContext {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultCtx
}

// Routes returns the routes, in matching order.
func (r *Router) Routes() []*Route {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*Route(nil), r.ordered...)
}

// Route returns the route with this name, or nil.
func (r *Router) Route(name string) *Route {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.collection.Get(name)
}

// Match finds the first route matching the request.
//
// It returns [ErrNotFound] when no route matches the path, and a
// [*MethodNotAllowedError] when some do but not for this method. For GET and
// HEAD requests, a path that only matches with (or without) a trailing slash
// yields a Match whose Redirect field is set.
func (r *Router) Match(ctx RequestContext) (*Match, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ctx.Method = strings.ToUpper(ctx.Method)
	if ctx.Path == "" {
		ctx.Path = "/"
	}
	match, allowed := r.match(ctx, ctx.Path)
	if match != nil {
		if !match.Route.allowsScheme(ctx.Scheme) {
			match.Redirect = match.Route.Schemes[0] + "://" + ctx.Host + (&url.URL{Path: ctx.Path}).EscapedPath()
		}
		return match, nil
	}
	if len(allowed) > 0 {
		sort.Strings(allowed)
		return nil, &MethodNotAllowedError{Allowed: allowed}
	}
	if (ctx.Method == "GET" || ctx.Method == "HEAD") && ctx.Path != "/" {
		toggled := ctx.Path + "/"
		if strings.HasSuffix(ctx.Path, "/") {
			toggled = strings.TrimRight(ctx.Path, "/")
		}
		if toggled != "" {
			if alt, _ := r.match(ctx, toggled); alt != nil {
				alt.Redirect = (&url.URL{Path: toggled}).EscapedPath()
				return alt, nil
			}
		}
	}
	return nil, ErrNotFound
}

func (r *Router) match(ctx RequestContext, path string) (*Match, []string) {
	var allowed []string
	seenMethod := map[string]bool{}

	try := func(index int) *Match {
		route := r.ordered[index]
		c := route.compiled
		var sub []string
		if !c.static {
			if !strings.HasPrefix(path, c.staticPrefix) {
				return nil
			}
			sub = c.regex.FindStringSubmatch(path)
			if sub == nil {
				return nil
			}
		}
		var hostSub []string
		if c.hostRegex != nil {
			host := ctx.Host
			if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
				host = host[:i]
			}
			hostSub = c.hostRegex.FindStringSubmatch(host)
			if hostSub == nil {
				return nil
			}
		}
		if !route.allowsMethod(ctx.Method) {
			for _, m := range route.Methods {
				if !seenMethod[m] {
					seenMethod[m] = true
					allowed = append(allowed, m)
				}
			}
			return nil
		}
		params := make(map[string]any, len(route.Defaults)+len(c.variables))
		for k, v := range route.Defaults {
			params[k] = v
		}
		if sub != nil {
			for i, name := range c.regex.SubexpNames() {
				// An optional variable that is absent keeps its default.
				if name != "" && sub[i] != "" {
					params[name] = sub[i]
				}
			}
		}
		if hostSub != nil {
			for i, name := range c.hostRegex.SubexpNames() {
				if name != "" && hostSub[i] != "" {
					params[name] = hostSub[i]
				}
			}
		}
		return &Match{Route: route, Params: params}
	}

	// Static and dynamic candidates are merged in matching order, so a
	// dynamic route registered first still wins over a static one.
	static := r.static[path]
	si, di := 0, 0
	for si < len(static) || di < len(r.dynamic) {
		var index int
		if di >= len(r.dynamic) || (si < len(static) && static[si] < r.dynamic[di]) {
			index = static[si]
			si++
		} else {
			index = r.dynamic[di]
			di++
		}
		if m := try(index); m != nil {
			return m, nil
		}
	}
	return nil, allowed
}

// Generate returns the absolute path of the named route.
// Symfony: UrlGeneratorInterface::generate() / the path() Twig function.
func (r *Router) Generate(name string, params Params) (string, error) {
	return r.GenerateFor(r.DefaultContext(), name, params, AbsolutePath)
}

// GenerateURL returns the absolute URL of the named route, using the default
// context for the scheme and host. Inside a request prefer [Router.GenerateFor]
// with the context of that request.
func (r *Router) GenerateURL(name string, params Params) (string, error) {
	return r.GenerateFor(r.DefaultContext(), name, params, AbsoluteURL)
}

// GenerateFor generates a URL of the requested type; the scheme and host of
// absolute URLs come from ctx.
func (r *Router) GenerateFor(ctx RequestContext, name string, params Params, ref ReferenceType) (string, error) {
	route := r.Route(name)
	if route == nil || route.compiled == nil {
		return "", &RouteNotFoundError{Name: name}
	}
	c := route.compiled
	used := map[string]bool{}

	value := func(variable string) (string, bool, error) {
		raw, given := params[variable]
		if given {
			used[variable] = true
		} else {
			def, hasDefault := route.Defaults[variable]
			if !hasDefault {
				return "", false, nil
			}
			raw = def
		}
		if raw == nil {
			return "", true, nil
		}
		s := fmt.Sprint(raw)
		if re := c.requirements[variable]; re != nil && !re.MatchString(s) {
			return "", true, &InvalidParameterError{Route: name, Parameter: variable, Requirement: route.Requirements[variable], Value: s}
		}
		return s, true, nil
	}

	var missing []string
	values := map[string]string{}
	for _, variable := range append(append([]string(nil), c.hostVars...), c.variables...) {
		v, ok, err := value(variable)
		if err != nil {
			return "", err
		}
		if !ok {
			missing = append(missing, variable)
			continue
		}
		values[variable] = v
	}
	if len(missing) > 0 {
		return "", &MissingParametersError{Route: name, Missing: missing}
	}

	// Trailing optional variables are dropped while they equal their
	// default, giving "/blog" rather than "/blog/1".
	last := len(c.tokens)
	for last > 0 {
		t := c.tokens[last-1]
		if !t.optional {
			break
		}
		def := ""
		if d := route.Defaults[t.variable]; d != nil {
			def = fmt.Sprint(d)
		}
		if values[t.variable] != def {
			break
		}
		last--
	}

	var path strings.Builder
	for _, t := range c.tokens[:last] {
		if t.variable == "" {
			path.WriteString(encodePath(t.text))
			continue
		}
		path.WriteString(t.prefix)
		path.WriteString(encodePath(values[t.variable]))
	}
	if path.Len() == 0 {
		path.WriteString("/")
	}
	out := path.String()

	query := url.Values{}
	fragment := ""
	for key, raw := range params {
		if used[key] {
			continue
		}
		if key == "_fragment" {
			fragment = fmt.Sprint(raw)
			continue
		}
		if raw == nil {
			continue
		}
		switch vs := raw.(type) {
		case []string:
			for _, v := range vs {
				query.Add(key, v)
			}
		default:
			query.Set(key, fmt.Sprint(raw))
		}
	}
	if encoded := query.Encode(); encoded != "" {
		out += "?" + encoded
	}
	if fragment != "" {
		out += "#" + url.PathEscape(fragment)
	}

	host := ctx.Host
	if c.hostRegex != nil {
		var hb strings.Builder
		for _, t := range c.hostTokens {
			if t.variable == "" {
				hb.WriteString(t.text)
			} else {
				hb.WriteString(t.prefix + values[t.variable])
			}
		}
		if port := portOf(ctx.Host); port != "" {
			hb.WriteString(":" + port)
		}
		if !strings.EqualFold(hb.String(), ctx.Host) && ref == AbsolutePath {
			// The route lives on another host: a bare path would be wrong.
			ref = NetworkPath
		}
		host = hb.String()
	}
	scheme := ctx.Scheme
	if len(route.Schemes) > 0 && !route.allowsScheme(scheme) {
		scheme = route.Schemes[0]
		if ref == AbsolutePath {
			ref = AbsoluteURL
		}
	}

	switch ref {
	case AbsoluteURL:
		return scheme + "://" + host + out, nil
	case NetworkPath:
		return "//" + host + out, nil
	default:
		return out, nil
	}
}

func portOf(host string) string {
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		return host[i+1:]
	}
	return ""
}

// encodePath percent-encodes a path fragment but keeps slashes, like
// Symfony's generator, so that catch-all variables stay readable.
func encodePath(s string) string {
	return strings.ReplaceAll(url.PathEscape(s), "%2F", "/")
}
