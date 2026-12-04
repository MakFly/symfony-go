package httpfoundation

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Response represents an HTTP response. A controller returns one and the
// kernel sends it. Symfony: Response and its subclasses (JsonResponse,
// RedirectResponse, StreamedResponse, BinaryFileResponse), which here are
// constructors of the same type.
type Response struct {
	StatusCode int
	// Header holds the response headers. Symfony: $response->headers.
	Header http.Header

	content []byte
	stream  func(w io.Writer) error
	file    string
	cookies []*http.Cookie
}

func statusOr(status []int, def int) int {
	if len(status) > 0 && status[0] != 0 {
		return status[0]
	}
	return def
}

// NewResponse creates a response with the given body. The status defaults to
// 200 and the Content-Type to "text/html; charset=UTF-8".
func NewResponse(content string, status ...int) *Response {
	return &Response{
		StatusCode: statusOr(status, http.StatusOK),
		Header:     http.Header{},
		content:    []byte(content),
	}
}

// NewJSONResponse creates a response whose body is data encoded as JSON.
// Like PHP's JsonResponse, the characters <, > and & are escaped so the
// payload can be embedded in HTML. It fails when data cannot be encoded.
// Symfony: JsonResponse.
func NewJSONResponse(data any, status ...int) (*Response, error) {
	body, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("cannot encode the response as JSON: %w", err)
	}
	r := NewResponse("", status...)
	r.content = body
	r.Header.Set("Content-Type", "application/json")
	return r, nil
}

// NewRedirectResponse creates a redirection to url. The status defaults to
// 302 Found. Symfony: RedirectResponse.
func NewRedirectResponse(url string, status ...int) *Response {
	code := statusOr(status, http.StatusFound)
	escaped := html.EscapeString(url)
	r := NewResponse(fmt.Sprintf(`<!DOCTYPE html>
<html>
    <head>
        <meta charset="UTF-8" />
        <meta http-equiv="refresh" content="0;url='%[1]s'" />
        <title>Redirecting to %[1]s</title>
    </head>
    <body>
        Redirecting to <a href="%[1]s">%[1]s</a>.
    </body>
</html>`, escaped), code)
	r.Header.Set("Location", url)
	return r
}

// NewStreamedResponse creates a response whose body is produced by callback
// while it is being sent. An error returned once the headers are sent cannot
// change the status any more; it is reported by [Response.Send].
// Symfony: StreamedResponse.
func NewStreamedResponse(callback func(w io.Writer) error, status ...int) *Response {
	r := NewResponse("", status...)
	r.stream = callback
	return r
}

// NewBinaryFileResponse creates a response serving a file from disk, with
// support for Range and conditional requests. Symfony: BinaryFileResponse.
func NewBinaryFileResponse(path string) *Response {
	r := NewResponse("")
	r.file = path
	return r
}

// SetContent replaces the body.
func (r *Response) SetContent(content string) *Response {
	r.content = []byte(content)
	return r
}

// SetContentBytes replaces the body.
func (r *Response) SetContentBytes(content []byte) *Response {
	r.content = content
	return r
}

// Content returns the body of a non-streamed response.
func (r *Response) Content() []byte { return r.content }

// IsStreamed reports whether the body is produced while sending (streamed
// callback or file).
func (r *Response) IsStreamed() bool { return r.stream != nil || r.file != "" }

// SetStatusCode sets the status code.
func (r *Response) SetStatusCode(code int) *Response {
	r.StatusCode = code
	return r
}

// SetHeader sets a header, replacing its previous values.
func (r *Response) SetHeader(name, value string) *Response {
	r.Header.Set(name, value)
	return r
}

// SetCookie adds a cookie to the response.
// Symfony: $response->headers->setCookie().
func (r *Response) SetCookie(cookie *http.Cookie) *Response {
	r.cookies = append(r.cookies, cookie)
	return r
}

// ClearCookie asks the browser to delete a cookie. The path and domain must
// be the ones the cookie was set with.
// Symfony: $response->headers->clearCookie().
func (r *Response) ClearCookie(name, path, domain string) *Response {
	if path == "" {
		path = "/"
	}
	return r.SetCookie(&http.Cookie{Name: name, Value: "", Path: path, Domain: domain, MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true})
}

// Cookies returns the cookies added with SetCookie.
func (r *Response) Cookies() []*http.Cookie { return r.cookies }

// SetDownload makes the browser save the response under filename.
// Symfony: ResponseHeaderBag::makeDisposition(DISPOSITION_ATTACHMENT).
func (r *Response) SetDownload(filename string) *Response {
	safe := strings.NewReplacer(`"`, "", `\`, "", "/", "", "\r", "", "\n", "").Replace(filepath.Base(filename))
	r.Header.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safe))
	return r
}

// IsSuccessful reports a 2xx status.
func (r *Response) IsSuccessful() bool { return r.StatusCode >= 200 && r.StatusCode < 300 }

// IsRedirection reports a 3xx status.
func (r *Response) IsRedirection() bool { return r.StatusCode >= 300 && r.StatusCode < 400 }

// IsClientError reports a 4xx status.
func (r *Response) IsClientError() bool { return r.StatusCode >= 400 && r.StatusCode < 500 }

// IsServerError reports a 5xx status.
func (r *Response) IsServerError() bool { return r.StatusCode >= 500 && r.StatusCode < 600 }

// IsRedirect reports whether the response redirects, to location if given.
func (r *Response) IsRedirect(location ...string) bool {
	switch r.StatusCode {
	case http.StatusCreated, http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return len(location) == 0 || r.Header.Get("Location") == location[0]
	}
	return false
}

// --- HTTP cache ---------------------------------------------------------

func (r *Response) cacheControl() map[string]string {
	directives := map[string]string{}
	for _, part := range strings.Split(r.Header.Get("Cache-Control"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		directives[strings.ToLower(name)] = value
	}
	return directives
}

func (r *Response) setCacheControl(directives map[string]string) {
	order := []string{"public", "private", "no-cache", "no-store", "must-revalidate", "max-age", "s-maxage", "immutable"}
	var parts []string
	seen := map[string]bool{}
	emit := func(name string) {
		value, ok := directives[name]
		if !ok || seen[name] {
			return
		}
		seen[name] = true
		if value != "" {
			parts = append(parts, name+"="+value)
		} else {
			parts = append(parts, name)
		}
	}
	for _, name := range order {
		emit(name)
	}
	for name := range directives {
		emit(name)
	}
	if len(parts) == 0 {
		r.Header.Del("Cache-Control")
		return
	}
	r.Header.Set("Cache-Control", strings.Join(parts, ", "))
}

// SetPublic marks the response cacheable by shared caches.
func (r *Response) SetPublic() *Response {
	d := r.cacheControl()
	delete(d, "private")
	d["public"] = ""
	r.setCacheControl(d)
	return r
}

// SetPrivate marks the response as specific to one user.
func (r *Response) SetPrivate() *Response {
	d := r.cacheControl()
	delete(d, "public")
	d["private"] = ""
	r.setCacheControl(d)
	return r
}

// SetMaxAge sets how long a browser may reuse the response.
func (r *Response) SetMaxAge(d time.Duration) *Response {
	directives := r.cacheControl()
	directives["max-age"] = strconv.Itoa(int(d.Seconds()))
	r.setCacheControl(directives)
	return r
}

// SetSharedMaxAge sets how long a shared cache may reuse the response, and
// makes it public.
func (r *Response) SetSharedMaxAge(d time.Duration) *Response {
	directives := r.cacheControl()
	delete(directives, "private")
	directives["public"] = ""
	directives["s-maxage"] = strconv.Itoa(int(d.Seconds()))
	r.setCacheControl(directives)
	return r
}

// SetNoStore forbids any cache from storing the response.
func (r *Response) SetNoStore() *Response {
	r.setCacheControl(map[string]string{"no-store": "", "private": ""})
	return r
}

// SetETag sets the entity tag. Symfony: Response::setEtag().
func (r *Response) SetETag(etag string, weak bool) *Response {
	if etag == "" {
		r.Header.Del("ETag")
		return r
	}
	if !strings.HasPrefix(etag, `"`) && !strings.HasPrefix(etag, `W/"`) {
		etag = `"` + etag + `"`
	}
	if weak && !strings.HasPrefix(etag, "W/") {
		etag = "W/" + etag
	}
	r.Header.Set("ETag", etag)
	return r
}

// SetLastModified sets the Last-Modified header.
func (r *Response) SetLastModified(t time.Time) *Response {
	r.Header.Set("Last-Modified", t.UTC().Format(http.TimeFormat))
	return r
}

// IsNotModified compares the validators of the response (ETag,
// Last-Modified) with the conditional headers of the request. When the
// client copy is still valid it turns the response into a 304 and returns
// true. Symfony: Response::isNotModified().
func (r *Response) IsNotModified(req *Request) bool {
	if !req.IsMethodSafe() {
		return false
	}
	notModified := false
	etag := r.Header.Get("ETag")
	if inm := req.Header.Get("If-None-Match"); inm != "" {
		// If-None-Match takes precedence over If-Modified-Since.
		if etag != "" {
			for _, candidate := range strings.Split(inm, ",") {
				candidate = strings.TrimSpace(candidate)
				if candidate == "*" || strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(etag, "W/") {
					notModified = true
					break
				}
			}
		}
	} else if ims := req.Header.Get("If-Modified-Since"); ims != "" {
		if lm := r.Header.Get("Last-Modified"); lm != "" {
			since, err1 := http.ParseTime(ims)
			modified, err2 := http.ParseTime(lm)
			notModified = err1 == nil && err2 == nil && !modified.After(since)
		}
	}
	if notModified {
		r.SetNotModified()
	}
	return notModified
}

// SetNotModified turns the response into a 304 Not Modified.
func (r *Response) SetNotModified() *Response {
	r.StatusCode = http.StatusNotModified
	r.content = nil
	r.stream = nil
	r.file = ""
	for _, h := range []string{"Allow", "Content-Encoding", "Content-Language", "Content-Length", "Content-MD5", "Content-Type", "Last-Modified"} {
		r.Header.Del(h)
	}
	return r
}

// --- Sending ------------------------------------------------------------

func bodyless(status int) bool {
	return (status >= 100 && status < 200) || status == http.StatusNoContent || status == http.StatusNotModified
}

// Send writes the response to w. req may be nil; when given it is used to
// omit the body of HEAD requests and to serve files with Range support.
// Symfony: Response::prepare() followed by send().
func (r *Response) Send(w http.ResponseWriter, req *http.Request) error {
	status := r.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	header := w.Header()
	for name, values := range r.Header {
		header[name] = append([]string(nil), values...)
	}
	for _, cookie := range r.cookies {
		if v := cookie.String(); v != "" {
			header.Add("Set-Cookie", v)
		}
	}

	if r.file != "" && !bodyless(status) {
		return r.sendFile(w, req, status)
	}

	head := req != nil && req.Method == http.MethodHead
	if bodyless(status) {
		header.Del("Content-Type")
		header.Del("Content-Length")
		w.WriteHeader(status)
		return nil
	}
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "text/html; charset=UTF-8")
	} else if ct := header.Get("Content-Type"); strings.HasPrefix(ct, "text/") && !strings.Contains(strings.ToLower(ct), "charset") {
		header.Set("Content-Type", ct+"; charset=UTF-8")
	}

	if r.stream != nil {
		header.Del("Content-Length")
		w.WriteHeader(status)
		if head {
			return nil
		}
		if err := r.stream(flushWriter{w}); err != nil {
			return fmt.Errorf("streamed response interrupted: %w", err)
		}
		return nil
	}

	header.Set("Content-Length", strconv.Itoa(len(r.content)))
	w.WriteHeader(status)
	if head {
		return nil
	}
	if _, err := w.Write(r.content); err != nil {
		return fmt.Errorf("cannot write the response: %w", err)
	}
	return nil
}

func (r *Response) sendFile(w http.ResponseWriter, req *http.Request, status int) error {
	f, err := os.Open(r.file)
	if err != nil {
		return fmt.Errorf("cannot open the file to send: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot stat the file to send: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("cannot send %q: it is a directory", r.file)
	}
	if req == nil {
		req = &http.Request{Method: http.MethodGet, Header: http.Header{}}
	}
	if status != http.StatusOK {
		// ServeContent decides the status itself (200, 206, 304, 416); a
		// custom one is only honoured for a plain full-body answer.
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.WriteHeader(status)
		if req.Method == http.MethodHead {
			return nil
		}
		_, err := io.Copy(w, f)
		return err
	}
	http.ServeContent(w, req, filepath.Base(r.file), info.ModTime(), f)
	return nil
}

// flushWriter flushes after each write so streamed chunks reach the client
// as they are produced.
type flushWriter struct {
	w http.ResponseWriter
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if flusher, ok := f.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}
