package framework

import (
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"strings"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
)

// ErrorListener logs the errors of a request and turns them into an error
// response: an HTML page, or an RFC 7807 "problem" document when the client
// asks for JSON. In debug mode the response describes the error; otherwise
// it only gives the status, and the details stay in the logs.
// Symfony: ErrorListener + ErrorController.
//
// Outside of debug mode, and with the TemplatingBundle, the HTML page can be
// customised with the templates error/error404.html.tmpl (one per status)
// and error/error.html.tmpl, which receive status_code and status_text.
// Symfony: templates/bundles/TwigBundle/Exception/error404.html.twig.
type ErrorListener struct {
	container *di.Container
	logger    *slog.Logger
	debug     bool
}

// Subscribe implements event.Subscriber.
func (l *ErrorListener) Subscribe(d *event.Dispatcher) {
	event.Listen(d, l.onException, event.Priority(-128))
}

func (l *ErrorListener) onException(e *httpkernel.ExceptionEvent) error {
	err := e.Err()
	status, headers := httpkernel.StatusOf(err)
	r := e.Request

	attrs := []any{"error", err.Error(), "status", status, "method", r.Method, "path", r.PathInfo()}
	var panicErr *httpkernel.PanicError
	if errors.As(err, &panicErr) {
		attrs = append(attrs, "stack", string(panicErr.Stack))
	}
	if status >= 500 {
		l.logger.Error("Uncaught error", attrs...)
	} else {
		l.logger.Warn("Request error", attrs...)
	}

	resp := l.render(r, err, status)
	// Headers carried by the error: Allow, Retry-After, WWW-Authenticate…
	for name, values := range headers {
		resp.Header[name] = append([]string(nil), values...)
	}
	e.SetResponse(resp)
	return nil
}

func wantsJSON(r *httpfoundation.Request) bool {
	switch r.PreferredFormat("") {
	case "json":
		return true
	case "":
		return r.ContentFormat() == "json" || r.IsXMLHTTPRequest()
	}
	return false
}

func (l *ErrorListener) render(r *httpfoundation.Request, err error, status int) *httpfoundation.Response {
	statusText := http.StatusText(status)
	if wantsJSON(r) {
		return l.renderProblem(err, status, statusText)
	}
	if l.debug {
		return httpfoundation.NewResponse(debugPage(r, err, status, statusText), status)
	}
	if templates, gerr := di.Get[Templates](l.container); gerr == nil {
		for _, name := range []string{fmt.Sprintf("error/error%d.html.tmpl", status), "error/error.html.tmpl"} {
			if !templates.Exists(name) {
				continue
			}
			body, rerr := templates.RenderView(r, name, map[string]any{"status_code": status, "status_text": statusText})
			if rerr == nil {
				return httpfoundation.NewResponse(body, status)
			}
			// A broken error template must not hide the original error.
			l.logger.Error("cannot render the error template", "template", name, "error", rerr)
		}
	}
	return httpfoundation.NewResponse(productionPage(status, statusText), status)
}

// renderProblem builds the application/problem+json document, in the shape
// Symfony's serializer gives to errors.
func (l *ErrorListener) renderProblem(err error, status int, statusText string) *httpfoundation.Response {
	problem := map[string]any{
		"type":   "https://tools.ietf.org/html/rfc2616#section-10",
		"title":  "An error occurred",
		"status": status,
		"detail": statusText,
	}
	var detailer ProblemDetailer
	if errors.As(err, &detailer) {
		// Members provided by the error itself (the violations of an
		// invalid payload): they describe the client's own request, so
		// they are sent in every environment.
		for name, value := range detailer.ProblemDetails() {
			if name != "status" {
				problem[name] = value
			}
		}
	} else if l.debug {
		problem["detail"] = err.Error()
		problem["class"] = errorChain(err)
		var panicErr *httpkernel.PanicError
		if errors.As(err, &panicErr) {
			problem["trace"] = strings.Split(strings.TrimSpace(string(panicErr.Stack)), "\n")
		}
	}
	resp, jerr := httpfoundation.NewJSONResponse(problem, status)
	if jerr != nil {
		resp = httpfoundation.NewResponse(fmt.Sprintf(`{"title":"An error occurred","status":%d}`, status), status)
	}
	resp.Header.Set("Content-Type", "application/problem+json")
	return resp
}

// errorChain lists the types of an error and of the errors it wraps.
func errorChain(err error) []string {
	var chain []string
	for err != nil && len(chain) < 16 {
		chain = append(chain, fmt.Sprintf("%T", err))
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			errs := u.Unwrap()
			if len(errs) == 0 {
				return chain
			}
			err = errs[0]
		default:
			return chain
		}
	}
	return chain
}

const pageStyle = `*{box-sizing:border-box}body{margin:0;font:15px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Helvetica,Arial,sans-serif;background:#f6f7f9;color:#1c1e21}
header{background:#1c1e21;color:#fff;padding:28px 40px}header .status{font-size:13px;letter-spacing:.08em;text-transform:uppercase;color:#9aa4b2}
header h1{margin:6px 0 0;font-size:24px;font-weight:600;line-height:1.35;word-break:break-word}
main{padding:28px 40px;max-width:1100px}h2{font-size:13px;letter-spacing:.08em;text-transform:uppercase;color:#5f6b7a;margin:28px 0 8px}
table{border-collapse:collapse;width:100%;background:#fff;border:1px solid #dfe3e8;border-radius:6px}td{padding:8px 12px;border-top:1px solid #eef0f3;vertical-align:top;word-break:break-word}
tr:first-child td{border-top:0}td:first-child{width:180px;color:#5f6b7a;white-space:nowrap}
pre{background:#fff;border:1px solid #dfe3e8;border-radius:6px;padding:14px 16px;overflow:auto;font:12.5px/1.55 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;margin:0}
code{font:13px ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}.hint{color:#5f6b7a}a{color:#0b63ce}`

func debugPage(r *httpfoundation.Request, err error, status int, statusText string) string {
	esc := html.EscapeString
	var sb strings.Builder
	fmt.Fprintf(&sb, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="robots" content="noindex,nofollow">`+
		`<meta name="viewport" content="width=device-width,initial-scale=1"><title>%s (%d %s)</title><style>%s</style></head><body>`,
		esc(err.Error()), status, esc(statusText), pageStyle)
	fmt.Fprintf(&sb, `<header><div class="status">HTTP %d %s</div><h1>%s</h1></header><main>`, status, esc(statusText), esc(err.Error()))

	sb.WriteString(`<h2>Error chain</h2><table>`)
	current := err
	for depth := 0; current != nil && depth < 16; depth++ {
		fmt.Fprintf(&sb, `<tr><td><code>%s</code></td><td>%s</td></tr>`, esc(fmt.Sprintf("%T", current)), esc(current.Error()))
		unwrapper, ok := current.(interface{ Unwrap() error })
		if !ok {
			break
		}
		current = unwrapper.Unwrap()
	}
	sb.WriteString(`</table>`)

	var panicErr *httpkernel.PanicError
	if errors.As(err, &panicErr) {
		fmt.Fprintf(&sb, `<h2>Stack trace</h2><pre>%s</pre>`, esc(strings.TrimSpace(string(panicErr.Stack))))
	}

	sb.WriteString(`<h2>Request</h2><table>`)
	row := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&sb, `<tr><td>%s</td><td><code>%s</code></td></tr>`, esc(name), esc(value))
		}
	}
	row("Method", r.Method)
	row("URI", r.URI())
	row("Route", r.Attributes.String("_route"))
	row("Client IP", r.ClientIP())
	row("Accept", r.Header.Get("Accept"))
	row("Content-Type", r.Header.Get("Content-Type"))
	sb.WriteString(`</table>`)
	sb.WriteString(`<p class="hint">This page is shown because debug mode is on. In production the visitor only sees the status, and the details go to the logs.</p>`)
	sb.WriteString(`</main></body></html>`)
	return sb.String()
}

func productionPage(status int, statusText string) string {
	return fmt.Sprintf(`<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="robots" content="noindex,nofollow">`+
		`<meta name="viewport" content="width=device-width,initial-scale=1"><title>An Error Occurred: %[2]s</title><style>%[3]s</style></head><body>`+
		`<header><div class="status">HTTP %[1]d</div><h1>Oops! An Error Occurred</h1></header>`+
		`<main><p>The server returned a "%[1]d %[2]s".</p>`+
		`<p class="hint">Something is broken. Please let us know what you were doing when this error occurred. We will fix it as soon as possible. Sorry for any inconvenience caused.</p>`+
		`</main></body></html>`, status, html.EscapeString(statusText), pageStyle)
}

func welcomePage() string {
	return fmt.Sprintf(`<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="robots" content="noindex,nofollow">`+
		`<meta name="viewport" content="width=device-width,initial-scale=1"><title>Welcome to Symfony Go</title><style>%s</style></head><body>`+
		`<header><div class="status">Symfony Go %s</div><h1>Welcome to Symfony Go</h1></header>`+
		`<main><p>Your application is ready. You are seeing this page because debug mode is on and no route is configured yet.</p>`+
		`<h2>Next step</h2><pre>// src/controller/home.go
func (c *HomeController) Routes(r *framework.Routes) {
	r.Get("app_home", "/", c.Index)
}

// config/services.go
services.Register(controller.NewHomeController)</pre>`+
		`<p class="hint">Run <code>bin/console debug:router</code> to list the routes of the application.</p>`+
		`</main></body></html>`, pageStyle, html.EscapeString(Version))
}
