package framework

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/routing"
)

// ContainerAware is implemented by services that receive the container
// right after being built. Embedding AbstractController implements it.
type ContainerAware interface {
	SetContainer(c *di.Container)
}

// AbstractController provides the helpers of Symfony's AbstractController.
// Embed it in a controller:
//
//	type BlogController struct {
//		framework.AbstractController
//		posts *repository.PostRepository
//	}
//
//	func NewBlogController(posts *repository.PostRepository) *BlogController {
//		return &BlogController{posts: posts}
//	}
//
//	func (c *BlogController) Show(r *httpfoundation.Request) (*httpfoundation.Response, error) {
//		post, err := c.posts.FindBySlug(r.Context(), r.Attributes.String("slug"))
//		if err != nil {
//			return nil, c.CreateNotFoundException("The post does not exist", err)
//		}
//		return c.Render(r, "blog/show.html.tmpl", framework.TemplateVars{"post": post})
//	}
//
// The helpers return (response, error), the signature of an action, so they
// can be returned directly.
//
// Helpers backed by another bundle (Render, IsGranted, payload validation)
// say which bundle to enable when it is missing.
type AbstractController struct {
	container *di.Container
}

// SetContainer implements ContainerAware. The framework calls it.
func (c *AbstractController) SetContainer(container *di.Container) { c.container = container }

func (c *AbstractController) mustContainer() *di.Container {
	if c.container == nil {
		panic("framework: the controller has no container: register its constructor in config/services.go instead of building it by hand")
	}
	return c.container
}

func statusOr(status []int, def int) int {
	if len(status) > 0 && status[0] != 0 {
		return status[0]
	}
	return def
}

// TemplateVars is the data given to a template.
type TemplateVars = map[string]any

// RenderView renders a template to a string. Symfony: renderView().
func (c *AbstractController) RenderView(r *httpfoundation.Request, view string, vars TemplateVars) (string, error) {
	templates, err := di.Get[Templates](c.mustContainer())
	if err != nil {
		return "", errors.New("cannot render a template: the TemplatingBundle is not enabled; add templatingbundle.New(...) to config/bundles.go")
	}
	return templates.RenderView(r, view, vars)
}

// Render renders a template into a response. Symfony: render().
func (c *AbstractController) Render(r *httpfoundation.Request, view string, vars TemplateVars, status ...int) (*httpfoundation.Response, error) {
	body, err := c.RenderView(r, view, vars)
	if err != nil {
		return nil, err
	}
	return httpfoundation.NewResponse(body, statusOr(status, http.StatusOK)), nil
}

// JSON returns a JSON response. Symfony: json().
func (c *AbstractController) JSON(data any, status ...int) (*httpfoundation.Response, error) {
	return httpfoundation.NewJSONResponse(data, status...)
}

// Redirect returns a redirection to a URL (302 by default).
// Symfony: redirect().
func (c *AbstractController) Redirect(url string, status ...int) (*httpfoundation.Response, error) {
	return httpfoundation.NewRedirectResponse(url, status...), nil
}

// RedirectToRoute returns a redirection to a route (302 by default).
// Symfony: redirectToRoute().
func (c *AbstractController) RedirectToRoute(route string, params routing.Params, status ...int) (*httpfoundation.Response, error) {
	url, err := c.GenerateURL(route, params)
	if err != nil {
		return nil, err
	}
	return httpfoundation.NewRedirectResponse(url, status...), nil
}

// GenerateURL returns the path of a route. Symfony: generateUrl().
func (c *AbstractController) GenerateURL(route string, params routing.Params) (string, error) {
	router, err := di.Get[*routing.Router](c.mustContainer())
	if err != nil {
		return "", err
	}
	return router.Generate(route, params)
}

// GenerateAbsoluteURL returns the absolute URL of a route, with the scheme
// and host of the request.
// Symfony: generateUrl($route, $params, UrlGeneratorInterface::ABSOLUTE_URL).
func (c *AbstractController) GenerateAbsoluteURL(r *httpfoundation.Request, route string, params routing.Params) (string, error) {
	router, err := di.Get[*routing.Router](c.mustContainer())
	if err != nil {
		return "", err
	}
	return router.GenerateFor(routing.RequestContext{Scheme: r.Scheme(), Host: r.HTTPHost()}, route, params, routing.AbsoluteURL)
}

// AddFlash stores a flash message in the session. Symfony: addFlash().
func (c *AbstractController) AddFlash(r *httpfoundation.Request, kind, message string) {
	r.Session().AddFlash(kind, message)
}

// CreateNotFoundException returns a 404 error.
// Symfony: createNotFoundException().
func (c *AbstractController) CreateNotFoundException(message string, cause ...error) error {
	if message == "" {
		message = "Not Found"
	}
	return httpkernel.NotFound(message, cause...)
}

// CreateAccessDeniedException returns a 403 error.
// Symfony: createAccessDeniedException().
func (c *AbstractController) CreateAccessDeniedException(message string, cause ...error) error {
	if message == "" {
		message = "Access Denied."
	}
	return httpkernel.AccessDenied(message, cause...)
}

// File returns a response sending a file; with a download name the browser
// saves it instead of displaying it. Symfony: file().
func (c *AbstractController) File(path string, downloadName ...string) (*httpfoundation.Response, error) {
	resp := httpfoundation.NewBinaryFileResponse(path)
	if len(downloadName) > 0 && downloadName[0] != "" {
		resp.SetDownload(downloadName[0])
	}
	return resp, nil
}

// Stream returns a response whose body is written by callback while it is
// sent. Symfony: stream().
func (c *AbstractController) Stream(callback func(w io.Writer) error, status ...int) (*httpfoundation.Response, error) {
	return httpfoundation.NewStreamedResponse(callback, status...), nil
}

// Parameter returns a container parameter, or nil. Symfony: getParameter().
func (c *AbstractController) Parameter(name string) any {
	v, _ := c.mustContainer().Parameter(name)
	return v
}

// --- Security (SecurityBundle) -------------------------------------------

func firstSubject(subject []any) any {
	if len(subject) > 0 {
		return subject[0]
	}
	return nil
}

func mustSecurity(c *di.Container) Security {
	security, err := di.Get[Security](c)
	if err != nil {
		panic("framework: authorization needs the SecurityBundle: add securitybundle.New(...) to config/bundles.go")
	}
	return security
}

// User returns the authenticated user of the request, or nil — also when
// the SecurityBundle is not enabled. Symfony: getUser().
func (c *AbstractController) User(r *httpfoundation.Request) User {
	security, err := di.Get[Security](c.mustContainer())
	if err != nil {
		return nil
	}
	return security.User(r.Context())
}

// IsGranted reports whether the current user is granted the attribute (a
// role, or anything a voter understands), optionally on a subject.
// Symfony: isGranted().
func (c *AbstractController) IsGranted(r *httpfoundation.Request, attribute string, subject ...any) bool {
	return mustSecurity(c.mustContainer()).IsGranted(r.Context(), attribute, firstSubject(subject))
}

// DenyAccessUnlessGranted returns an access denied error unless the current
// user is granted the attribute. The SecurityBundle turns that error into a
// redirection to the login page for a visitor who is not logged in, and into
// a 403 otherwise. Symfony: denyAccessUnlessGranted().
//
//	if err := c.DenyAccessUnlessGranted(r, "POST_EDIT", post); err != nil {
//		return nil, err
//	}
func (c *AbstractController) DenyAccessUnlessGranted(r *httpfoundation.Request, attribute string, subject ...any) error {
	return mustSecurity(c.mustContainer()).DenyAccessUnlessGranted(r.Context(), attribute, firstSubject(subject))
}

// --- Request payloads ----------------------------------------------------

// MapRequestPayload decodes the request body (JSON, or a submitted form)
// into the struct pointed to by target, then validates it with the
// ValidatorBundle. A malformed body is a 400, an unsupported content type a
// 415, and an invalid payload a 422 carrying the list of violations.
// Symfony: #[MapRequestPayload].
//
//	var input CreatePost
//	if err := c.MapRequestPayload(r, &input); err != nil {
//		return nil, err
//	}
//
// A payload declaring constraints is refused when the ValidatorBundle is
// not enabled, rather than accepted without being checked.
func (c *AbstractController) MapRequestPayload(r *httpfoundation.Request, target any) error {
	switch r.ContentFormat() {
	case "json":
		if err := r.DecodeJSON(target); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return httpkernel.PayloadTooLarge("The request body is too large.", err)
			}
			return httpkernel.BadRequest("Request payload contains invalid JSON data.", err)
		}
	case "":
		if err := decodeForm(r, target); err != nil {
			return err
		}
	default:
		return httpkernel.UnsupportedMediaType(fmt.Sprintf("Unsupported format, expects \"json\" or a form, but %q given.", r.ContentFormat()))
	}

	validator, err := di.Get[PayloadValidator](c.mustContainer())
	if err != nil {
		if reflect.ValueOf(target).MethodByName("Constraints").IsValid() {
			return fmt.Errorf("%T declares validation constraints but the ValidatorBundle is not enabled; add validatorbundle.New() to config/bundles.go", target)
		}
		return nil
	}
	return validator.ValidatePayload(r.Context(), target)
}
