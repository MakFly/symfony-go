package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultTimeout bounds one attempt — connection, request and reading
	// the answer — when [WithTimeout] is not used. net/http has no timeout
	// by default, which lets a silent server hold a worker forever.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxResponseSize bounds the size of an answer when
	// [WithMaxResponseSize] is not used.
	DefaultMaxResponseSize = 10 << 20
)

// ErrResponseTooLarge is returned when an answer is larger than the limit
// set by [WithMaxResponseSize].
var ErrResponseTooLarge = errors.New("httpclient: the response is larger than the configured limit")

// Client calls one remote service. It is safe for concurrent use; create one
// per service and share it, so that its connections, its retry policy and
// its circuit breaker are shared too. Symfony: HttpClientInterface, and
// ScopingHttpClient for the base URI and default options.
type Client struct {
	http    *http.Client
	base    *url.URL
	header  http.Header
	auth    func(*http.Request)
	timeout time.Duration
	maxBody int64
	retry   Retry
	breaker *breaker
	logger  *slog.Logger

	// Seams for the tests of this package.
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	rand  func() float64
}

// Option configures a [Client].
type Option func(*Client) error

// WithBaseURI sets the URL the request targets are resolved against, as a
// link is resolved in a page: with the base "https://api.example.com/v1/",
// the target "users" is "https://api.example.com/v1/users" and "/users" is
// "https://api.example.com/users". Mind the trailing slash of the base.
//
// A client with a base URI only talks to that host: a target pointing
// somewhere else is refused, so that the credentials of the client cannot
// be sent to another service by a URL built from untrusted data.
// Symfony: base_uri.
func WithBaseURI(raw string) Option {
	return func(c *Client) error {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("httpclient: the base URI must be an absolute http or https URL")
		}
		if u.User != nil {
			return errors.New("httpclient: the base URI must not hold credentials; use WithBasicAuth or WithBearer")
		}
		c.base = u
		return nil
	}
}

// WithHeader sets a header sent with every request. Symfony: headers.
func WithHeader(name, value string) Option {
	return func(c *Client) error {
		c.header.Set(name, value)
		return nil
	}
}

// WithBearer authenticates every request with "Authorization: Bearer".
// Symfony: auth_bearer.
func WithBearer(token string) Option {
	return func(c *Client) error {
		if token == "" {
			return errors.New("httpclient: the bearer token is empty; is its environment variable defined?")
		}
		c.auth = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
		return nil
	}
}

// WithBasicAuth authenticates every request with HTTP Basic.
// Symfony: auth_basic.
func WithBasicAuth(username, password string) Option {
	return func(c *Client) error {
		c.auth = func(r *http.Request) { r.SetBasicAuth(username, password) }
		return nil
	}
}

// WithTimeout bounds each attempt: connecting, sending, and reading the
// whole answer. The default is [DefaultTimeout]. The context given to a
// request bounds the request as a whole, retries and waits included.
// Symfony: timeout and max_duration.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) error {
		if d <= 0 {
			return errors.New("httpclient: the timeout must be positive")
		}
		c.timeout = d
		return nil
	}
}

// WithMaxResponseSize bounds the size of an answer, in bytes. A larger one
// fails with [ErrResponseTooLarge]. The default is [DefaultMaxResponseSize].
func WithMaxResponseSize(n int64) Option {
	return func(c *Client) error {
		if n <= 0 {
			return errors.New("httpclient: the maximum response size must be positive")
		}
		c.maxBody = n
		return nil
	}
}

// WithMaxRedirects sets how many redirects are followed; 0 follows none and
// returns the 3xx answer. The default is the one of net/http: 10.
// Symfony: max_redirects.
func WithMaxRedirects(n int) Option {
	return func(c *Client) error {
		if n < 0 {
			return errors.New("httpclient: the number of redirects cannot be negative")
		}
		c.http.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
			if len(via) > n {
				if n == 0 {
					return http.ErrUseLastResponse
				}
				return fmt.Errorf("stopped after %d redirects", n)
			}
			return nil
		}
		return nil
	}
}

// WithTransport replaces the transport: a tuned *http.Transport, an
// instrumented one, or a [MockTransport] in tests.
func WithTransport(transport http.RoundTripper) Option {
	return func(c *Client) error {
		if transport == nil {
			return errors.New("httpclient: the transport is nil")
		}
		c.http.Transport = transport
		return nil
	}
}

// WithLogger logs each attempt at debug level and each retry at warning
// level. Only the method, host, path, status and duration are logged: never
// the query string, the headers or the bodies, which hold secrets.
func WithLogger(logger *slog.Logger) Option {
	return func(c *Client) error {
		c.logger = logger
		return nil
	}
}

// New returns a client. Without options it has a timeout of
// [DefaultTimeout], a response limit of [DefaultMaxResponseSize], no retry
// and no circuit breaker.
func New(opts ...Option) (*Client, error) {
	c := &Client{
		http:    &http.Client{},
		header:  http.Header{},
		timeout: DefaultTimeout,
		maxBody: DefaultMaxResponseSize,
		logger:  slog.New(slog.DiscardHandler),
		now:     time.Now,
		rand:    rand.Float64,
		sleep: func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// MustNew is [New] panicking on an invalid option, for clients built from
// constants.
func MustNew(opts ...Option) *Client {
	c, err := New(opts...)
	if err != nil {
		panic(err)
	}
	return c
}

// request is what the options of one call build.
type request struct {
	query      url.Values
	header     http.Header
	body       []byte
	hasBody    bool
	idempotent bool
	timeout    time.Duration
}

// RequestOption configures one request.
type RequestOption func(*request) error

// Query adds parameters to the query string. Symfony: query.
func Query(values url.Values) RequestOption {
	return func(r *request) error {
		for name, list := range values {
			for _, value := range list {
				r.query.Add(name, value)
			}
		}
		return nil
	}
}

// Header sets a header of this request, replacing the client's default.
func Header(name, value string) RequestOption {
	return func(r *request) error {
		r.header.Set(name, value)
		return nil
	}
}

// JSON sends v encoded as JSON. Symfony: json.
func JSON(v any) RequestOption {
	return func(r *request) error {
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("httpclient: cannot encode the request body as JSON: %w", err)
		}
		r.body, r.hasBody = data, true
		r.header.Set("Content-Type", "application/json")
		return nil
	}
}

// Form sends values as a URL-encoded form. Symfony: body with an array.
func Form(values url.Values) RequestOption {
	return func(r *request) error {
		r.body, r.hasBody = []byte(values.Encode()), true
		r.header.Set("Content-Type", "application/x-www-form-urlencoded")
		return nil
	}
}

// Body sends data as is, with the given content type. The body is kept in
// memory so that it can be sent again by a retry.
func Body(contentType string, data []byte) RequestOption {
	return func(r *request) error {
		r.body, r.hasBody = data, true
		if contentType != "" {
			r.header.Set("Content-Type", contentType)
		}
		return nil
	}
}

// Idempotent declares that sending this request twice has the effect of
// sending it once, which allows it to be retried after a timeout or a
// server error even though its method (POST, PATCH) says otherwise.
func Idempotent() RequestOption {
	return func(r *request) error {
		r.idempotent = true
		return nil
	}
}

// IdempotencyKey sends the "Idempotency-Key" header, by which services such
// as payment providers recognize a repeated request, and marks the request
// [Idempotent]. Use a key derived from the operation (an order id), never a
// random one generated per attempt.
func IdempotencyKey(key string) RequestOption {
	return func(r *request) error {
		if key == "" {
			return errors.New("httpclient: the idempotency key is empty")
		}
		r.header.Set("Idempotency-Key", key)
		r.idempotent = true
		return nil
	}
}

// Timeout overrides, for this request, the timeout of each attempt.
func Timeout(d time.Duration) RequestOption {
	return func(r *request) error {
		if d <= 0 {
			return errors.New("httpclient: the timeout must be positive")
		}
		r.timeout = d
		return nil
	}
}

// Response is a complete answer, body read. Symfony: ResponseInterface.
type Response struct {
	StatusCode int
	Header     http.Header
	// Attempts is the number of requests that were sent: 1 without retry.
	Attempts int

	body []byte
}

// Body returns the body of the answer. Symfony: getContent().
func (r *Response) Body() []byte { return r.body }

// String returns the body as a string.
func (r *Response) String() string { return string(r.body) }

// JSON decodes the body into v. Symfony: toArray().
func (r *Response) JSON(v any) error {
	if err := json.Unmarshal(r.body, v); err != nil {
		return fmt.Errorf("httpclient: cannot decode the response as JSON: %w", err)
	}
	return nil
}

// StatusError is the error returned for an answer with a status of 400 or
// more. The answer is in Response: its body often says what was wrong.
// Symfony: ClientException (4xx) and ServerException (5xx).
type StatusError struct {
	Response *Response
	Method   string
	// URL is the target without its query string, safe to log.
	URL string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("httpclient: %s %s returned %d %s", e.Method, e.URL, e.Response.StatusCode, http.StatusText(e.Response.StatusCode))
}

// IsStatus reports whether err is a [StatusError] with the given status.
func IsStatus(err error, status int) bool {
	var statusErr *StatusError
	return errors.As(err, &statusErr) && statusErr.Response.StatusCode == status
}

// Get sends a GET request.
func (c *Client) Get(ctx context.Context, target string, opts ...RequestOption) (*Response, error) {
	return c.Request(ctx, http.MethodGet, target, opts...)
}

// Post sends a POST request.
func (c *Client) Post(ctx context.Context, target string, opts ...RequestOption) (*Response, error) {
	return c.Request(ctx, http.MethodPost, target, opts...)
}

// Put sends a PUT request.
func (c *Client) Put(ctx context.Context, target string, opts ...RequestOption) (*Response, error) {
	return c.Request(ctx, http.MethodPut, target, opts...)
}

// Patch sends a PATCH request.
func (c *Client) Patch(ctx context.Context, target string, opts ...RequestOption) (*Response, error) {
	return c.Request(ctx, http.MethodPatch, target, opts...)
}

// Delete sends a DELETE request.
func (c *Client) Delete(ctx context.Context, target string, opts ...RequestOption) (*Response, error) {
	return c.Request(ctx, http.MethodDelete, target, opts...)
}

// Request sends a request and returns its answer once fully read.
//
// The error is nil for an answer with a status below 400. Otherwise it is:
// a [*StatusError] for a 4xx or 5xx answer; [ErrCircuitOpen] when the
// circuit breaker refuses the call; the context's error when ctx ended; or
// an error describing why no answer was obtained (connection refused,
// timeout, [ErrResponseTooLarge]…). With [WithRetry], the error is the one
// of the last attempt.
func (c *Client) Request(ctx context.Context, method, target string, opts ...RequestOption) (*Response, error) {
	method = strings.ToUpper(method)
	rq := &request{query: url.Values{}, header: http.Header{}}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(rq); err != nil {
			return nil, err
		}
	}
	u, err := c.resolve(target, rq.query)
	if err != nil {
		return nil, err
	}
	safeURL := redact(u)
	timeout := c.timeout
	if rq.timeout > 0 {
		timeout = rq.timeout
	}

	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.breaker.allow(c.now()); err != nil {
			return nil, fmt.Errorf("%w: %s %s was not sent", err, method, safeURL)
		}

		started := c.now()
		resp, err := c.attempt(ctx, method, u, rq, timeout)
		if err != nil && ctx.Err() != nil {
			// The caller gave up: this says nothing about the service.
			c.breaker.abandon()
			return nil, ctx.Err()
		}
		status := 0
		if resp != nil {
			status = resp.StatusCode
			resp.Attempts = attempt
		}
		c.breaker.record(c.now(), err == nil && status < 500)
		c.logger.Debug("http request", "method", method, "url", safeURL, "status", status, "attempt", attempt, "duration", c.now().Sub(started))

		if err == nil && status < 400 {
			return resp, nil
		}
		if err == nil {
			err = &StatusError{Response: resp, Method: method, URL: safeURL}
		} else {
			err = fmt.Errorf("httpclient: %s %s: %w", method, safeURL, err)
		}

		if attempt > c.retry.MaxRetries || !c.retry.retryable(method, rq.idempotent, status, err) {
			return nil, err
		}
		delay := c.retry.delay(attempt, resp, c.now(), c.rand)
		if deadline, ok := ctx.Deadline(); ok && c.now().Add(delay).After(deadline) {
			// Waiting would only turn this error into a timeout.
			return nil, err
		}
		c.logger.Warn("http request failed, retrying", "method", method, "url", safeURL, "status", status, "attempt", attempt, "delay", delay)
		if serr := c.sleep(ctx, delay); serr != nil {
			return nil, serr
		}
	}
}

// resolve builds the URL of a request from its target.
func (c *Client) resolve(target string, query url.Values) (*url.URL, error) {
	ref, err := url.Parse(target)
	if err != nil {
		return nil, errors.New("httpclient: the request target is not a valid URL")
	}
	u := ref
	if c.base != nil {
		u = c.base.ResolveReference(ref)
		if u.Scheme != c.base.Scheme || !strings.EqualFold(u.Host, c.base.Host) || u.User != nil {
			return nil, fmt.Errorf("httpclient: refusing to send a request to %q with a client bound to %q", u.Host, c.base.Host)
		}
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("httpclient: the request target must be an absolute http or https URL, or the client needs a base URI")
	}
	if len(query) > 0 {
		merged := u.Query()
		for name, values := range query {
			for _, value := range values {
				merged.Add(name, value)
			}
		}
		clone := *u
		clone.RawQuery = merged.Encode()
		u = &clone
	}
	return u, nil
}

// redact returns the URL as it may be logged or shown in an error: without
// credentials nor query string, where API keys travel.
func redact(u *url.URL) string {
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// attempt sends the request once and reads the answer.
func (c *Client) attempt(ctx context.Context, method string, u *url.URL, rq *request, timeout time.Duration) (*Response, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body io.Reader
	if rq.hasBody {
		body = bytes.NewReader(rq.body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, errors.New("invalid request")
	}
	for name, values := range c.header {
		req.Header[name] = append([]string(nil), values...)
	}
	if c.auth != nil {
		c.auth(req)
	}
	for name, values := range rq.header {
		req.Header[name] = append([]string(nil), values...)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, describe(err, timeout)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, c.maxBody+1))
	if err != nil {
		return nil, describe(err, timeout)
	}
	if int64(len(data)) > c.maxBody {
		return nil, ErrResponseTooLarge
	}
	return &Response{StatusCode: res.StatusCode, Header: res.Header, body: data}, nil
}

// describe strips what net/http adds to its errors: *url.Error repeats the
// whole URL, query string included.
func describe(err error, timeout time.Duration) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &timeoutError{after: timeout}
	}
	return err
}

type timeoutError struct{ after time.Duration }

func (e *timeoutError) Error() string   { return fmt.Sprintf("no complete answer after %s", e.after) }
func (e *timeoutError) Timeout() bool   { return true }
func (e *timeoutError) Unwrap() error   { return context.DeadlineExceeded }
func (e *timeoutError) Temporary() bool { return true }
