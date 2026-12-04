package httpfoundation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// DefaultMaxBodySize bounds the request body read by [Request.Content] and
// by form parsing when no limit was configured.
const DefaultMaxBodySize = 10 << 20

// TrustedProxies lists the reverse proxies whose X-Forwarded-* headers are
// honoured. The zero value trusts nobody: forwarded headers are ignored.
// Symfony: Request::setTrustedProxies() / framework.trusted_proxies.
type TrustedProxies struct {
	Prefixes []netip.Prefix
}

// ParseTrustedProxies parses a list of IPs and CIDR ranges. The special
// value "private_ranges" expands to the loopback and private networks, as in
// Symfony.
func ParseTrustedProxies(values ...string) (*TrustedProxies, error) {
	t := &TrustedProxies{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if v == "private_ranges" || v == "PRIVATE_SUBNETS" {
			for _, p := range []string{"127.0.0.0/8", "10.0.0.0/8", "192.168.0.0/16", "172.16.0.0/12", "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10"} {
				t.Prefixes = append(t.Prefixes, netip.MustParsePrefix(p))
			}
			continue
		}
		if strings.Contains(v, "/") {
			p, err := netip.ParsePrefix(v)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy %q: %w", v, err)
			}
			t.Prefixes = append(t.Prefixes, p)
			continue
		}
		addr, err := netip.ParseAddr(v)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q: %w", v, err)
		}
		t.Prefixes = append(t.Prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return t, nil
}

func (t *TrustedProxies) contains(ip string) bool {
	if t == nil {
		return false
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range t.Prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Request represents an HTTP request. It embeds the standard *http.Request:
// Method, URL, Header, Cookie(), FormFile() and the rest are available
// directly. Symfony: Request.
//
// A Request belongs to the goroutine serving it and is not safe for
// concurrent modification.
type Request struct {
	*http.Request

	// Attributes holds the route parameters ("slug", "_route",
	// "_route_params") and anything listeners attach to the request.
	// Symfony: $request->attributes.
	Attributes *ParameterBag
	// Query is the URL query string. Symfony: $request->query.
	Query *InputBag
	// Post is the submitted form (application/x-www-form-urlencoded or
	// multipart/form-data), parsed on first use.
	// Symfony: $request->request.
	Post *InputBag

	// MaxBodySize bounds what Content and form parsing read. Zero means
	// DefaultMaxBodySize.
	MaxBodySize int64

	trusted        *TrustedProxies
	session        *Session
	sessionFactory func() *Session
	content        []byte
	contentRead    bool
	contentErr     error
	locale         string
}

type requestKey struct{}

// NewRequest wraps a standard request.
// Symfony: Request::createFromGlobals().
func NewRequest(r *http.Request) *Request {
	req := &Request{
		Request:    r,
		Attributes: NewParameterBag(nil),
		Query:      NewInputBag(r.URL.Query()),
	}
	req.Post = &InputBag{load: req.parseForm}
	req.Request = r.WithContext(context.WithValue(r.Context(), requestKey{}, req))
	return req
}

// FromContext returns the request being handled, when ctx descends from the
// context of a request. It plays the role of Symfony's RequestStack for code
// that only receives a context.
func FromContext(ctx context.Context) (*Request, bool) {
	r, ok := ctx.Value(requestKey{}).(*Request)
	return r, ok
}

// SetContext replaces the request context, keeping the request reachable
// through [FromContext].
func (r *Request) SetContext(ctx context.Context) {
	r.Request = r.Request.WithContext(context.WithValue(ctx, requestKey{}, r))
}

// SetTrustedProxies declares which proxies may set X-Forwarded-* headers for
// this request. The kernel calls it from the framework configuration.
func (r *Request) SetTrustedProxies(t *TrustedProxies) { r.trusted = t }

func (r *Request) maxBody() int64 {
	if r.MaxBodySize > 0 {
		return r.MaxBodySize
	}
	return DefaultMaxBodySize
}

func (r *Request) parseForm() url.Values {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mediaType {
	case "application/x-www-form-urlencoded":
		if r.Body != nil && !r.contentRead {
			r.Body = http.MaxBytesReader(nil, r.Body, r.maxBody())
		}
		if err := r.Request.ParseForm(); err != nil {
			return url.Values{}
		}
		return r.PostForm
	case "multipart/form-data":
		if err := r.Request.ParseMultipartForm(r.maxBody()); err != nil {
			return url.Values{}
		}
		return r.PostForm
	}
	return url.Values{}
}

// Content returns the raw request body. It can be called several times.
// Reading more than MaxBodySize bytes fails with an *http.MaxBytesError.
// Symfony: Request::getContent().
func (r *Request) Content() ([]byte, error) {
	if r.contentRead {
		return r.content, r.contentErr
	}
	r.contentRead = true
	if r.Body == nil {
		return nil, nil
	}
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, r.maxBody()))
	if err != nil {
		r.contentErr = fmt.Errorf("cannot read the request body: %w", err)
		return nil, r.contentErr
	}
	r.content = data
	// Keep the body readable by code using the standard request.
	r.Body = io.NopCloser(bytes.NewReader(data))
	return data, nil
}

// ErrEmptyBody is returned by DecodeJSON when the request has no body.
var ErrEmptyBody = errors.New("the request body is empty")

// DecodeJSON decodes the JSON request body into v. Unknown fields are
// rejected so that a typo in a client payload is an error, not a silently
// ignored key. Symfony: Request::toArray() / #[MapRequestPayload].
func (r *Request) DecodeJSON(v any) error {
	data, err := r.Content()
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return ErrEmptyBody
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if dec.More() {
		return errors.New("invalid JSON body: unexpected data after the JSON value")
	}
	return nil
}

// PathInfo returns the decoded request path, always starting with "/".
// Symfony: Request::getPathInfo().
func (r *Request) PathInfo() string {
	if r.URL.Path == "" {
		return "/"
	}
	return r.URL.Path
}

func (r *Request) fromTrustedProxy() bool {
	if r.trusted == nil {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return r.trusted.contains(host)
}

// IsSecure reports whether the request was made over HTTPS, taking
// X-Forwarded-Proto into account when it comes from a trusted proxy.
// Symfony: Request::isSecure().
func (r *Request) IsSecure() bool {
	if r.fromTrustedProxy() {
		if proto := firstForwarded(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			return strings.EqualFold(proto, "https") || strings.EqualFold(proto, "on")
		}
	}
	return r.TLS != nil
}

// Scheme returns "https" or "http". Symfony: Request::getScheme().
func (r *Request) Scheme() string {
	if r.IsSecure() {
		return "https"
	}
	return "http"
}

// HTTPHost returns the host the client asked for, with its port when it is
// not the default one. X-Forwarded-Host is honoured from a trusted proxy.
// Symfony: Request::getHttpHost().
func (r *Request) HTTPHost() string {
	host := r.Host
	if r.fromTrustedProxy() {
		if fwd := firstForwarded(r.Header.Get("X-Forwarded-Host")); fwd != "" {
			host = fwd
		}
	}
	if h, port, err := net.SplitHostPort(host); err == nil {
		if (port == "80" && !r.IsSecure()) || (port == "443" && r.IsSecure()) {
			return h
		}
	}
	return host
}

// SchemeAndHTTPHost returns e.g. "https://example.com:8443".
// Symfony: Request::getSchemeAndHttpHost().
func (r *Request) SchemeAndHTTPHost() string {
	return r.Scheme() + "://" + r.HTTPHost()
}

// URI returns the absolute URI of the request.
// Symfony: Request::getUri().
func (r *Request) URI() string {
	return r.SchemeAndHTTPHost() + r.URL.RequestURI()
}

// ClientIP returns the address of the client. Behind trusted proxies it is
// the right-most address of X-Forwarded-For that is not itself a trusted
// proxy; a forwarded header sent by an untrusted peer is ignored, since
// anyone can forge it. Symfony: Request::getClientIp().
func (r *Request) ClientIP() string {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	if !r.fromTrustedProxy() {
		return remote
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip == "" {
			continue
		}
		if _, err := netip.ParseAddr(ip); err != nil {
			break
		}
		if !r.trusted.contains(ip) {
			return ip
		}
	}
	return remote
}

func firstForwarded(header string) string {
	if i := strings.Index(header, ","); i >= 0 {
		header = header[:i]
	}
	return strings.TrimSpace(header)
}

// IsMethod reports whether the request uses this method (case-insensitive).
func (r *Request) IsMethod(method string) bool {
	return strings.EqualFold(r.Method, method)
}

// IsMethodSafe reports whether the method is read-only (GET, HEAD, OPTIONS,
// TRACE). Symfony: Request::isMethodSafe().
func (r *Request) IsMethodSafe() bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// IsXMLHTTPRequest reports whether the X-Requested-With header says the
// request is an XMLHttpRequest. Symfony: Request::isXmlHttpRequest().
func (r *Request) IsXMLHTTPRequest() bool {
	return r.Header.Get("X-Requested-With") == "XMLHttpRequest"
}

var formats = map[string][]string{
	"html": {"text/html", "application/xhtml+xml"},
	"json": {"application/json", "application/x-json", "application/problem+json"},
	"xml":  {"text/xml", "application/xml", "application/x-xml"},
	"txt":  {"text/plain"},
	"js":   {"application/javascript", "text/javascript"},
	"css":  {"text/css"},
	"rss":  {"application/rss+xml"},
	"atom": {"application/atom+xml"},
	"csv":  {"text/csv"},
}

// MimeType returns the main MIME type of a format ("json" gives
// "application/json"), or "". Symfony: Request::getMimeType().
func MimeType(format string) string {
	if types := formats[format]; len(types) > 0 {
		return types[0]
	}
	return ""
}

// FormatOf returns the format of a MIME type ("application/json" gives
// "json"), or "". Symfony: Request::getFormat().
func FormatOf(mimeType string) string {
	mediaType, _, err := mime.ParseMediaType(mimeType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0])
	}
	for format, types := range formats {
		for _, t := range types {
			if t == mediaType {
				return format
			}
		}
	}
	if strings.HasSuffix(mediaType, "+json") {
		return "json"
	}
	if strings.HasSuffix(mediaType, "+xml") {
		return "xml"
	}
	return ""
}

// PreferredFormat returns the format the response should use: the "_format"
// route attribute when set, otherwise the first known format of the Accept
// header by descending quality, otherwise def.
// Symfony: Request::getPreferredFormat().
func (r *Request) PreferredFormat(def string) string {
	if f := r.Attributes.String("_format"); f != "" {
		return f
	}
	type accepted struct {
		format string
		q      float64
		index  int
	}
	var list []accepted
	for i, part := range strings.Split(r.Header.Get("Accept"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		q := 1.0
		mediaType, params, err := mime.ParseMediaType(part)
		if err != nil {
			continue
		}
		if raw, ok := params["q"]; ok {
			if parsed, err := strconv.ParseFloat(raw, 64); err == nil {
				q = parsed
			}
		}
		if format := FormatOf(mediaType); format != "" && q > 0 {
			list = append(list, accepted{format, q, i})
		}
	}
	if len(list) == 0 {
		return def
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].q != list[j].q {
			return list[i].q > list[j].q
		}
		return list[i].index < list[j].index
	})
	return list[0].format
}

// ContentFormat returns the format of the request body from its
// Content-Type ("json", "xml"…), or "".
// Symfony: Request::getContentTypeFormat().
func (r *Request) ContentFormat() string {
	return FormatOf(r.Header.Get("Content-Type"))
}

// Locale returns the request locale, or "" when none was set.
func (r *Request) Locale() string { return r.locale }

// SetLocale sets the request locale.
func (r *Request) SetLocale(locale string) { r.locale = locale }

// HasSession reports whether a session is available for this request.
func (r *Request) HasSession() bool {
	return r.session != nil || r.sessionFactory != nil
}

// Session returns the session of the request. The session is only started
// (and its cookie only sent) once it is read or written.
//
// It panics when sessions are not enabled, which is a configuration error;
// check [Request.HasSession] in code that must work without sessions.
// Symfony: Request::getSession(), which throws SessionNotFoundException.
func (r *Request) Session() *Session {
	if r.session == nil {
		if r.sessionFactory == nil {
			panic("httpfoundation: there is currently no session available; enable sessions in the framework configuration")
		}
		r.session = r.sessionFactory()
	}
	return r.session
}

// SetSession attaches a session to the request.
func (r *Request) SetSession(s *Session) { r.session = s }

// SetSessionFactory attaches a function creating the session on first use.
func (r *Request) SetSessionFactory(factory func() *Session) { r.sessionFactory = factory }

// CurrentSession returns the session if one was already created for this
// request, without creating it.
func (r *Request) CurrentSession() *Session { return r.session }
