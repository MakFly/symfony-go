// Package browserkit simulates a browser for functional tests: it sends
// requests straight to an http.Handler (the kernel of the application),
// without any network, keeps cookies between requests and offers assertions
// on the responses. Symfony: the BrowserKit component and WebTestCase.
//
//	func TestHomepage(t *testing.T) {
//		client := browserkit.NewClient(t, framework.BootTest(t, src.NewKernel))
//		client.Get("/").AssertSuccessful().AssertSee("Welcome")
//	}
package browserkit

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
)

// TB is the part of testing.TB the client needs.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
}

// Client is a test browser. It is not safe for concurrent use: create one
// per test, like a visitor. Symfony: KernelBrowser.
type Client struct {
	t               TB
	handler         http.Handler
	jar             http.CookieJar
	base            *url.URL
	followRedirects bool
	maxRedirects    int
	headers         http.Header
}

// NewClient returns a client sending its requests to handler, as
// http://localhost. Redirections are not followed unless FollowRedirects is
// called, so that a test can assert on them — the default of Symfony.
func NewClient(t TB, handler http.Handler) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		t:            t,
		handler:      handler,
		jar:          jar,
		base:         &url.URL{Scheme: "http", Host: "localhost"},
		maxRedirects: 10,
		headers:      http.Header{},
	}
}

// FollowRedirects makes the client follow redirections automatically.
func (c *Client) FollowRedirects(follow bool) *Client {
	c.followRedirects = follow
	return c
}

// SetBaseURL changes the scheme and host of the requests, e.g.
// "https://admin.example.com".
func (c *Client) SetBaseURL(raw string) *Client {
	c.t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		c.t.Fatalf("browserkit: invalid base URL %q", raw)
		return c
	}
	c.base = &url.URL{Scheme: u.Scheme, Host: u.Host}
	return c
}

// SetHeader sets a header sent with every request of this client.
// Symfony: $client->setServerParameter('HTTP_…').
func (c *Client) SetHeader(name, value string) *Client {
	c.headers.Set(name, value)
	return c
}

// Cookie returns the value of a cookie held by the client for path "/".
func (c *Client) Cookie(name string) (string, bool) {
	for _, cookie := range c.jar.Cookies(c.base) {
		if cookie.Name == name {
			return cookie.Value, true
		}
	}
	return "", false
}

// SetCookie gives the client a cookie, as if a previous response had set it.
func (c *Client) SetCookie(cookie *http.Cookie) *Client {
	c.jar.SetCookies(c.base, []*http.Cookie{cookie})
	return c
}

// Get sends a GET request.
func (c *Client) Get(target string, headers ...string) *Response {
	c.t.Helper()
	return c.Request(http.MethodGet, target, nil, headers...)
}

// Delete sends a DELETE request.
func (c *Client) Delete(target string, headers ...string) *Response {
	c.t.Helper()
	return c.Request(http.MethodDelete, target, nil, headers...)
}

// PostForm submits a form.
func (c *Client) PostForm(target string, form url.Values, headers ...string) *Response {
	c.t.Helper()
	headers = append([]string{"Content-Type", "application/x-www-form-urlencoded"}, headers...)
	return c.Request(http.MethodPost, target, strings.NewReader(form.Encode()), headers...)
}

// JSON sends payload encoded as JSON with the given method, and asks for a
// JSON answer. Symfony: $client->jsonRequest().
func (c *Client) JSON(method, target string, payload any, headers ...string) *Response {
	c.t.Helper()
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			c.t.Fatalf("browserkit: cannot encode the JSON payload: %v", err)
			return &Response{t: c.t, client: c, Header: http.Header{}}
		}
		body = bytes.NewReader(data)
	}
	headers = append([]string{"Content-Type", "application/json", "Accept", "application/json"}, headers...)
	return c.Request(method, target, body, headers...)
}

// Request sends a request. target is a path ("/blog?page=2") or an absolute
// URL; headers are name, value pairs. Symfony: $client->request().
func (c *Client) Request(method, target string, body io.Reader, headers ...string) *Response {
	c.t.Helper()
	if len(headers)%2 != 0 {
		c.t.Fatalf("browserkit: headers must be given as name, value pairs")
		return &Response{t: c.t, client: c, Header: http.Header{}}
	}
	u, err := c.base.Parse(target)
	if err != nil {
		c.t.Fatalf("browserkit: invalid URL %q: %v", target, err)
		return &Response{t: c.t, client: c, Header: http.Header{}}
	}

	resp := c.do(method, u, body, headers)
	for hops := 0; c.followRedirects && resp.isRedirection(); hops++ {
		if hops >= c.maxRedirects {
			c.t.Fatalf("browserkit: stopped after %d redirections, last one to %s", c.maxRedirects, resp.Header.Get("Location"))
			break
		}
		next, err := u.Parse(resp.Header.Get("Location"))
		if err != nil {
			c.t.Fatalf("browserkit: invalid redirection %q: %v", resp.Header.Get("Location"), err)
			break
		}
		// Like a browser: 307 and 308 replay the request, the others GET.
		nextMethod := http.MethodGet
		if resp.StatusCode == http.StatusTemporaryRedirect || resp.StatusCode == http.StatusPermanentRedirect {
			nextMethod = method
		}
		u, method = next, nextMethod
		resp = c.do(method, u, nil, nil)
	}
	return resp
}

func (c *Client) do(method string, u *url.URL, body io.Reader, headers []string) *Response {
	req := httptest.NewRequest(method, u.String(), body)
	req.Host = u.Host
	for name, values := range c.headers {
		req.Header[name] = append([]string(nil), values...)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	for _, cookie := range c.jar.Cookies(u) {
		req.AddCookie(cookie)
	}

	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	result := rec.Result()
	c.jar.SetCookies(u, result.Cookies())

	return &Response{
		t:          c.t,
		client:     c,
		URL:        u,
		StatusCode: result.StatusCode,
		Header:     result.Header,
		Body:       rec.Body.String(),
	}
}

// Response is the answer to a request, with assertions that report failures
// on the test and return the response for chaining.
type Response struct {
	t      TB
	client *Client

	URL        *url.URL
	StatusCode int
	Header     http.Header
	Body       string
}

func (r *Response) isRedirection() bool {
	return r.StatusCode >= 300 && r.StatusCode < 400 && r.Header.Get("Location") != ""
}

func (r *Response) excerpt() string {
	const max = 600
	body := strings.TrimSpace(r.Body)
	if len(body) > max {
		return body[:max] + "…"
	}
	return body
}

// AssertStatus checks the status code. Symfony: assertResponseStatusCodeSame().
func (r *Response) AssertStatus(want int) *Response {
	r.t.Helper()
	if r.StatusCode != want {
		r.t.Errorf("expected status %d, got %d for %s\n%s", want, r.StatusCode, r.URL, r.excerpt())
	}
	return r
}

// AssertSuccessful checks for a 2xx status. Symfony: assertResponseIsSuccessful().
func (r *Response) AssertSuccessful() *Response {
	r.t.Helper()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		r.t.Errorf("expected a successful response, got %d for %s\n%s", r.StatusCode, r.URL, r.excerpt())
	}
	return r
}

// AssertRedirect checks that the response redirects, to location when one
// is given. Symfony: assertResponseRedirects().
func (r *Response) AssertRedirect(location ...string) *Response {
	r.t.Helper()
	if !r.isRedirection() {
		r.t.Errorf("expected a redirection, got %d for %s\n%s", r.StatusCode, r.URL, r.excerpt())
		return r
	}
	if len(location) > 0 && r.Header.Get("Location") != location[0] {
		r.t.Errorf("expected a redirection to %q, got %q", location[0], r.Header.Get("Location"))
	}
	return r
}

// AssertHeader checks the value of a response header.
// Symfony: assertResponseHeaderSame().
func (r *Response) AssertHeader(name, want string) *Response {
	r.t.Helper()
	if got := r.Header.Get(name); got != want {
		r.t.Errorf("expected header %s to be %q, got %q", name, want, got)
	}
	return r
}

// AssertSee checks that the body contains text.
// Symfony: assertSelectorTextContains(), without the selector.
func (r *Response) AssertSee(text string) *Response {
	r.t.Helper()
	if !strings.Contains(r.Body, text) {
		r.t.Errorf("expected the response to contain %q for %s\n%s", text, r.URL, r.excerpt())
	}
	return r
}

// AssertDontSee checks that the body does not contain text.
func (r *Response) AssertDontSee(text string) *Response {
	r.t.Helper()
	if strings.Contains(r.Body, text) {
		r.t.Errorf("expected the response not to contain %q for %s", text, r.URL)
	}
	return r
}

// DecodeJSON decodes the body into v and fails the test when it is not
// valid JSON.
func (r *Response) DecodeJSON(v any) *Response {
	r.t.Helper()
	if err := json.Unmarshal([]byte(r.Body), v); err != nil {
		r.t.Fatalf("the response is not valid JSON: %v\n%s", err, r.excerpt())
	}
	return r
}

// AssertJSON checks that the body is the JSON encoding of want, ignoring
// key order and formatting.
func (r *Response) AssertJSON(want any) *Response {
	r.t.Helper()
	wantRaw, err := json.Marshal(want)
	if err != nil {
		r.t.Fatalf("browserkit: cannot encode the expected JSON: %v", err)
		return r
	}
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(r.Body), &gotValue); err != nil {
		r.t.Errorf("the response is not valid JSON: %v\n%s", err, r.excerpt())
		return r
	}
	_ = json.Unmarshal(wantRaw, &wantValue)
	if !reflect.DeepEqual(gotValue, wantValue) {
		r.t.Errorf("unexpected JSON for %s\n got: %s\nwant: %s", r.URL, strings.TrimSpace(r.Body), wantRaw)
	}
	return r
}

// FollowRedirect follows the redirection of this response.
// Symfony: $client->followRedirect().
func (r *Response) FollowRedirect() *Response {
	r.t.Helper()
	if !r.isRedirection() {
		r.t.Fatalf("the response is not a redirection (status %d)", r.StatusCode)
		return r
	}
	next, err := r.URL.Parse(r.Header.Get("Location"))
	if err != nil {
		r.t.Fatalf("invalid redirection %q: %v", r.Header.Get("Location"), err)
		return r
	}
	return r.client.do(http.MethodGet, next, nil, nil)
}
