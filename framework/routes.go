package framework

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/routing"
)

// Routes is what a controller uses to declare its routes. The controller
// argument of Add, Get, Post… is type-checked at compile time.
type Routes = routing.Configurator[httpkernel.Controller]

// RoutedController is implemented by controllers declaring their routes.
// A service implementing it is tagged as a controller automatically.
//
// Symfony declares routes with #[Route] attributes above the actions; Go has
// no attributes, so the routes live in a method next to the actions:
//
//	func (c *BlogController) Routes(r *framework.Routes) {
//		blog := r.Group("/blog", "blog_")
//		blog.Get("index", "/", c.Index)
//		blog.Get("show", "/{slug}", c.Show)
//	}
type RoutedController interface {
	Routes(r *Routes)
}

// RouteConfigurator is what config/routes.go receives.
// Symfony: RoutingConfigurator.
type RouteConfigurator struct {
	*Routes
	controllers []RoutedController
}

// ImportControllers loads the routes declared by every controller service.
// Symfony: `controllers: { resource: ../src/Controller/, type: attribute }`.
func (rc *RouteConfigurator) ImportControllers() {
	for _, controller := range rc.controllers {
		controller.Routes(rc.Routes)
	}
}

// ImportControllersUnder loads the routes of every controller under a common
// path and name prefix. Symfony: the `prefix` and `name_prefix` import keys.
func (rc *RouteConfigurator) ImportControllersUnder(pathPrefix, namePrefix string) {
	group := rc.Routes.Group(pathPrefix, namePrefix)
	for _, controller := range rc.controllers {
		controller.Routes(group)
	}
}

// Import loads routes declared by a function — typically the exported
// Routes function of a bundle — under a path and name prefix chosen by the
// application. Symfony: importing the routes of a bundle with `resource`,
// `prefix` and `name_prefix`.
//
//	routes.Import("/admin", "admin_", adminbundle.Routes)
func (rc *RouteConfigurator) Import(pathPrefix, namePrefix string, load func(r *Routes)) {
	load(rc.Routes.Group(pathPrefix, namePrefix))
}

// RouterListener matches the request against the routes and stores the
// result in the request attributes. Symfony: RouterListener.
type RouterListener struct {
	router *routing.Router
	logger *slog.Logger
	debug  bool
}

// Subscribe implements event.Subscriber.
func (l *RouterListener) Subscribe(d *event.Dispatcher) {
	event.Listen(d, l.onRequest, event.Priority(32))
}

func (l *RouterListener) onRequest(e *httpkernel.RequestEvent) error {
	r := e.Request
	if r.Attributes.Has(httpkernel.ControllerAttribute) {
		// Routing was already done (sub-request, forward).
		return nil
	}
	match, err := l.router.Match(routing.RequestContext{
		Method: r.Method,
		Scheme: r.Scheme(),
		Host:   r.HTTPHost(),
		Path:   r.PathInfo(),
	})
	if err != nil {
		var notAllowed *routing.MethodNotAllowedError
		switch {
		case errors.Is(err, routing.ErrNotFound):
			if l.debug && len(l.router.Routes()) == 0 {
				e.SetResponse(httpfoundation.NewResponse(welcomePage(), http.StatusNotFound))
				return nil
			}
			return httpkernel.NotFound(fmt.Sprintf(`No route found for "%s %s"`, r.Method, r.URI()))
		case errors.As(err, &notAllowed):
			return httpkernel.MethodNotAllowed(notAllowed.Allowed, fmt.Sprintf(`No route found for "%s %s": Method Not Allowed (Allow: %s)`, r.Method, r.URI(), strings.Join(notAllowed.Allowed, ", ")))
		}
		return err
	}
	if match.Redirect != "" {
		target := match.Redirect
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		e.SetResponse(httpfoundation.NewRedirectResponse(target, http.StatusMovedPermanently))
		return nil
	}

	routeParams := make(map[string]any, len(match.Params))
	for name, value := range match.Params {
		r.Attributes.Set(name, value)
		routeParams[name] = value
	}
	r.Attributes.Set("_route", match.Route.Name)
	r.Attributes.Set("_route_params", routeParams)
	r.Attributes.Set(httpkernel.ControllerAttribute, match.Route.Controller)
	l.logger.Debug("Matched route", "route", match.Route.Name, "method", r.Method, "path", r.PathInfo())
	return nil
}

// HostListener refuses the requests whose Host header is not one the
// application answers to. Symfony: Request::setTrustedHosts().
type HostListener struct {
	patterns []*regexp.Regexp
}

// Subscribe implements event.Subscriber. It runs before everything else:
// neither the session nor the router may act on an untrusted host.
func (l *HostListener) Subscribe(d *event.Dispatcher) {
	event.Listen(d, l.onRequest, event.Priority(256))
}

func (l *HostListener) onRequest(e *httpkernel.RequestEvent) error {
	if !e.IsMainRequest() {
		return nil
	}
	host := e.Request.HTTPHost()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	for _, pattern := range l.patterns {
		if pattern.MatchString(host) {
			return nil
		}
	}
	return httpkernel.BadRequest(fmt.Sprintf("Untrusted Host %q.", host))
}

// SessionListener gives each request its (lazy) session and saves it when
// the response is ready. Symfony: SessionListener.
type SessionListener struct {
	config  SessionConfig
	handler httpfoundation.SessionHandler
	logger  *slog.Logger
}

// NoAutoCacheControlHeader, set on a response, keeps its Cache-Control
// header untouched although the session was used. The header itself is not
// sent. Symfony: Symfony-Session-NoAutoCacheControl.
const NoAutoCacheControlHeader = "Symfony-Session-NoAutoCacheControl"

// Subscribe implements event.Subscriber.
func (l *SessionListener) Subscribe(d *event.Dispatcher) {
	event.Listen(d, l.onRequest, event.Priority(128))
	event.Listen(d, l.onResponse, event.Priority(-1000))
}

func (l *SessionListener) onRequest(e *httpkernel.RequestEvent) error {
	if !e.IsMainRequest() || e.Request.HasSession() {
		return nil
	}
	r := e.Request
	r.SetSessionFactory(func() *httpfoundation.Session {
		id := ""
		if cookie, err := r.Cookie(l.config.Name); err == nil {
			id = cookie.Value
		}
		return httpfoundation.NewSession(r.Context(), l.handler, l.config.Name, id, l.config.IdleTimeout)
	})
	return nil
}

func (l *SessionListener) onResponse(e *httpkernel.ResponseEvent) error {
	if !e.IsMainRequest() {
		return nil
	}
	keepCacheControl := e.Response.Header.Get(NoAutoCacheControlHeader) != ""
	e.Response.Header.Del(NoAutoCacheControlHeader)

	session := e.Request.CurrentSession()
	if session == nil || !session.IsStarted() {
		return nil
	}
	sendCookie, err := session.Save()
	if err != nil {
		// The page itself is fine: losing the session write must not turn
		// it into an error page, but it must be visible in the logs.
		l.logger.Error("cannot save the session", "error", err)
	}
	if sendCookie {
		cookie := &http.Cookie{
			Name:     l.config.Name,
			Value:    session.ID(),
			Path:     l.config.CookiePath,
			Domain:   l.config.CookieDomain,
			HttpOnly: true,
			SameSite: l.config.CookieSameSite,
			Secure:   l.config.CookieSecure == CookieSecureAlways || (l.config.CookieSecure == CookieSecureAuto && e.Request.IsSecure()),
		}
		if l.config.CookieLifetime > 0 {
			cookie.MaxAge = int(l.config.CookieLifetime.Seconds())
		}
		e.Response.SetCookie(cookie)
	}
	// A response built from a session is specific to one visitor: it must
	// not be stored by a shared cache.
	if !keepCacheControl {
		e.Response.Header.Set("Cache-Control", "max-age=0, must-revalidate, private")
	}
	return nil
}
