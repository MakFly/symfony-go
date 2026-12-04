package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// clock is a manual clock: sleeping advances it instead of waiting.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func newTestClient(t *testing.T, transport http.RoundTripper, opts ...Option) (*Client, *clock) {
	t.Helper()
	all := append([]Option{WithBaseURI("https://api.example.com/v1/")}, opts...)
	if transport != nil {
		all = append(all, WithTransport(transport))
	}
	client, err := New(all...)
	if err != nil {
		t.Fatal(err)
	}
	clk := newClock()
	client.now, client.sleep, client.rand = clk.Now, clk.Sleep, func() float64 { return 0.5 } // 0.5: no jitter
	return client, clk
}

func TestRequestIsBuiltFromClientAndCallOptions(t *testing.T) {
	transport := NewMockTransport(RespondJSON(201, map[string]any{"id": "ch_1", "amount": 1200}, "X-Request-Id", "req_9"))
	client, _ := newTestClient(t, transport, WithBearer("sk_test"), WithHeader("Accept", "application/json"), WithHeader("X-Default", "client"))

	resp, err := client.Post(context.Background(), "charges?expand=customer",
		JSON(map[string]any{"amount": 1200}), Query(url.Values{"limit": {"1"}}), Header("X-Default", "call"))
	if err != nil {
		t.Fatal(err)
	}
	var charge struct {
		ID     string
		Amount int
	}
	if err := resp.JSON(&charge); err != nil || charge.ID != "ch_1" || charge.Amount != 1200 {
		t.Fatalf("JSON = %+v, %v", charge, err)
	}
	if resp.StatusCode != 201 || resp.Attempts != 1 || resp.Header.Get("X-Request-Id") != "req_9" || !strings.Contains(resp.String(), "ch_1") {
		t.Fatalf("response = %+v", resp)
	}

	sent := transport.Requests()[0]
	if sent.Method != "POST" || sent.URL != "https://api.example.com/v1/charges?expand=customer&limit=1" {
		t.Fatalf("request = %s %s", sent.Method, sent.URL)
	}
	if string(sent.Body) != `{"amount":1200}` || sent.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("body = %s (%s)", sent.Body, sent.Header.Get("Content-Type"))
	}
	if sent.Header.Get("Authorization") != "Bearer sk_test" || sent.Header.Get("Accept") != "application/json" || sent.Header.Get("X-Default") != "call" {
		t.Fatalf("headers = %v", sent.Header)
	}
}

func TestFormBodyAndBasicAuth(t *testing.T) {
	transport := NewMockTransport(Respond(200, "ok"))
	client, _ := newTestClient(t, transport, WithBasicAuth("user", "p@ss"))
	if _, err := client.Put(context.Background(), "/absolute", Form(url.Values{"a": {"1 2"}})); err != nil {
		t.Fatal(err)
	}
	sent := transport.Requests()[0]
	user, pass, ok := (&http.Request{Header: sent.Header}).BasicAuth()
	if sent.URL != "https://api.example.com/absolute" || string(sent.Body) != "a=1+2" || !ok || user != "user" || pass != "p@ss" {
		t.Fatalf("request = %+v", sent)
	}
}

func TestClientWithBaseURIOnlyTalksToItsHost(t *testing.T) {
	transport := NewMockTransport(Respond(200, ""))
	client, _ := newTestClient(t, transport, WithBearer("secret-token"))
	for _, target := range []string{
		"https://evil.example.net/steal",
		"//evil.example.net/steal",
		"http://api.example.com/v1/downgraded",
		"https://user:pass@api.example.com/v1/x",
		"https://api.example.com:8443/other-port",
	} {
		if _, err := client.Get(context.Background(), target); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%s: err = %v", target, err)
		}
	}
	if len(transport.Requests()) != 0 {
		t.Fatalf("nothing must be sent, got %v", transport.Requests())
	}
	// The same host, written in full, is fine.
	if _, err := client.Get(context.Background(), "https://API.example.com/v1/ok"); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidConfigurationIsRefused(t *testing.T) {
	for name, opt := range map[string]Option{
		"relative base":        WithBaseURI("/v1"),
		"ftp base":             WithBaseURI("ftp://example.com/"),
		"credentials in base":  WithBaseURI("https://user:pass@example.com/"),
		"empty bearer":         WithBearer(""),
		"zero timeout":         WithTimeout(0),
		"negative size":        WithMaxResponseSize(-1),
		"nil transport":        WithTransport(nil),
		"negative retries":     WithRetry(Retry{MaxRetries: -1}),
		"jitter over 1":        WithRetry(Retry{MaxRetries: 1, Jitter: 2}),
		"breaker without time": WithCircuitBreaker(Breaker{FailureThreshold: 3}),
		"breaker threshold 0":  WithCircuitBreaker(Breaker{OpenFor: time.Second}),
	} {
		if _, err := New(opt); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	client, _ := New()
	if _, err := client.Get(context.Background(), "relative/without/base"); err == nil {
		t.Error("a relative target without base URI must be an error")
	}
	if _, err := client.Post(context.Background(), "https://example.com", JSON(make(chan int))); err == nil {
		t.Error("an unencodable body must be an error")
	}
	if _, err := client.Post(context.Background(), "https://example.com", IdempotencyKey("")); err == nil {
		t.Error("an empty idempotency key must be an error")
	}
}

func TestStatusErrorCarriesTheAnswer(t *testing.T) {
	transport := NewMockTransport(RespondJSON(422, map[string]string{"error": "card_declined"}), Respond(404, "nope"))
	client, _ := newTestClient(t, transport)

	resp, err := client.Post(context.Background(), "charges?api_key=SECRET")
	var status *StatusError
	if resp != nil || !errors.As(err, &status) {
		t.Fatalf("resp = %v, err = %v", resp, err)
	}
	var body map[string]string
	if status.Response.JSON(&body) != nil || body["error"] != "card_declined" || status.Response.StatusCode != 422 {
		t.Fatalf("answer = %s", status.Response.Body())
	}
	if got := err.Error(); got != "httpclient: POST https://api.example.com/v1/charges returned 422 Unprocessable Entity" {
		t.Fatalf("message = %q", got)
	}
	_, err = client.Get(context.Background(), "missing")
	if !IsStatus(err, 404) || IsStatus(err, 500) || IsStatus(nil, 404) {
		t.Fatalf("IsStatus: %v", err)
	}
}

func TestErrorsNeverShowTheQueryString(t *testing.T) {
	// A closed local port: net/http reports the full URL in its error.
	client, err := New(WithTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(context.Background(), "http://user:hunter2@127.0.0.1:1/path?api_key=SECRET")
	if err == nil {
		t.Fatal("expected a connection error")
	}
	for _, secret := range []string{"SECRET", "api_key", "hunter2"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error leaks %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "GET http://127.0.0.1:1/path") {
		t.Fatalf("the error must still say what was called: %v", err)
	}
}

func TestRetryPolicy(t *testing.T) {
	ctx := context.Background()
	retry := WithRetry(Retry{MaxRetries: 3, Delay: time.Second, Multiplier: 2, MaxDelay: 30 * time.Second})

	t.Run("retries until success and sends the body again", func(t *testing.T) {
		transport := NewMockTransport(Respond(503, ""), RespondError(io.ErrUnexpectedEOF), Respond(200, "done"))
		client, clk := newTestClient(t, transport, retry)
		resp, err := client.Put(ctx, "things/1", JSON(map[string]int{"n": 1}))
		if err != nil || resp.String() != "done" || resp.Attempts != 3 {
			t.Fatalf("resp = %+v, err = %v", resp, err)
		}
		if len(clk.sleeps) != 2 || clk.sleeps[0] != time.Second || clk.sleeps[1] != 2*time.Second {
			t.Fatalf("waits = %v", clk.sleeps)
		}
		for i, sent := range transport.Requests() {
			if string(sent.Body) != `{"n":1}` {
				t.Fatalf("attempt %d sent the body %q", i+1, sent.Body)
			}
		}
	})

	t.Run("gives up after MaxRetries with the last error", func(t *testing.T) {
		transport := NewMockTransport(Respond(503, "a"), Respond(503, "b"), Respond(503, "c"), Respond(503, "last"), Respond(200, "never"))
		client, clk := newTestClient(t, transport, retry)
		_, err := client.Get(ctx, "x")
		var status *StatusError
		if !errors.As(err, &status) || status.Response.String() != "last" || status.Response.Attempts != 4 {
			t.Fatalf("err = %v", err)
		}
		if len(clk.sleeps) != 3 || clk.sleeps[2] != 4*time.Second || transport.Remaining() != 1 {
			t.Fatalf("waits = %v, remaining = %d", clk.sleeps, transport.Remaining())
		}
	})

	for name, tc := range map[string]struct {
		method    string
		responder Responder
		opts      []RequestOption
		attempts  int
	}{
		"a 404 is final":                                {"GET", Respond(404, ""), nil, 1},
		"a 400 is final":                                {"PUT", Respond(400, ""), nil, 1},
		"POST is not sent again after a 500":            {"POST", Respond(500, ""), nil, 1},
		"POST is not sent again after a lost answer":    {"POST", RespondError(io.ErrUnexpectedEOF), nil, 1},
		"PATCH is not sent again after a 504":           {"PATCH", Respond(504, ""), nil, 1},
		"POST is sent again after a 503":                {"POST", Respond(503, ""), nil, 2},
		"POST is sent again after a 429":                {"POST", Respond(429, ""), nil, 2},
		"POST with an idempotency key, after a 500":     {"POST", Respond(500, ""), []RequestOption{IdempotencyKey("order-42")}, 2},
		"POST declared idempotent, after a lost answer": {"POST", RespondError(io.ErrUnexpectedEOF), []RequestOption{Idempotent()}, 2},
		"GET after a 500":                               {"GET", Respond(500, ""), nil, 2},
		"DELETE after a lost answer":                    {"DELETE", RespondError(io.ErrUnexpectedEOF), nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			transport := NewMockTransport(tc.responder, Respond(200, "ok"))
			client, _ := newTestClient(t, transport, retry)
			_, err := client.Request(ctx, tc.method, "x", tc.opts...)
			if got := len(transport.Requests()); got != tc.attempts {
				t.Fatalf("%d attempts, want %d (err = %v)", got, tc.attempts, err)
			}
			if (tc.attempts == 2) != (err == nil) {
				t.Fatalf("err = %v", err)
			}
		})
	}

	t.Run("the idempotency key is the same on every attempt", func(t *testing.T) {
		transport := NewMockTransport(Respond(500, ""), Respond(200, ""))
		client, _ := newTestClient(t, transport, retry)
		if _, err := client.Post(ctx, "charges", IdempotencyKey("order-42")); err != nil {
			t.Fatal(err)
		}
		for _, sent := range transport.Requests() {
			if sent.Header.Get("Idempotency-Key") != "order-42" {
				t.Fatalf("headers = %v", sent.Header)
			}
		}
	})

	t.Run("Retry-After decides, within MaxDelay", func(t *testing.T) {
		transport := NewMockTransport(
			Respond(429, "", "Retry-After", "7"),
			Respond(503, "", "Retry-After", "3600"),
			Respond(503, "", "Retry-After", "Fri, 04 Dec 2026 12:00:50 GMT"),
			Respond(200, ""),
		)
		client, clk := newTestClient(t, transport, retry)
		if _, err := client.Get(ctx, "x"); err != nil {
			t.Fatal(err)
		}
		// 7 s as asked; one hour capped to 30 s; then a date 13 s ahead of
		// the clock (12:00:00 + 7 + 30 = 12:00:37).
		want := []time.Duration{7 * time.Second, 30 * time.Second, 13 * time.Second}
		if len(clk.sleeps) != 3 || clk.sleeps[0] != want[0] || clk.sleeps[1] != want[1] || clk.sleeps[2] != want[2] {
			t.Fatalf("waits = %v, want %v", clk.sleeps, want)
		}
	})

	t.Run("jitter spreads the wait and huge exponents do not overflow", func(t *testing.T) {
		policy := Retry{MaxRetries: 500, Delay: time.Second, Multiplier: 2, Jitter: 0.1}
		low := policy.delay(1, nil, time.Time{}, func() float64 { return 0 })
		high := policy.delay(1, nil, time.Time{}, func() float64 { return 1 })
		if low != 900*time.Millisecond || high != 1100*time.Millisecond {
			t.Fatalf("jitter = %v .. %v", low, high)
		}
		if d := policy.delay(400, nil, time.Time{}, func() float64 { return 0.5 }); d <= 0 {
			t.Fatalf("overflow: %v", d)
		}
		policy.MaxDelay = time.Minute
		if d := policy.delay(400, nil, time.Time{}, func() float64 { return 0.5 }); d != time.Minute {
			t.Fatalf("cap: %v", d)
		}
	})

	t.Run("does not wait past the deadline of the caller", func(t *testing.T) {
		transport := NewMockTransport(Respond(503, ""), Respond(200, ""))
		client, clk := newTestClient(t, transport, retry)
		// The manual clock and the real one disagree: give the context a
		// deadline on the manual one.
		deadline, cancel := context.WithDeadline(ctx, time.Now().Add(time.Hour))
		defer cancel()
		client.now = func() time.Time { return time.Now().Add(time.Hour - 500*time.Millisecond) }
		_, err := client.Get(deadline, "x")
		if !IsStatus(err, 503) || len(clk.sleeps) != 0 || len(transport.Requests()) != 1 {
			t.Fatalf("err = %v, waits = %v", err, clk.sleeps)
		}
	})

	t.Run("a cancelled context stops the retries", func(t *testing.T) {
		transport := NewMockTransport(Respond(503, ""), Respond(200, ""))
		client, _ := newTestClient(t, transport, retry)
		cancelled, cancel := context.WithCancel(ctx)
		client.sleep = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}
		if _, err := client.Get(cancelled, "x"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if len(transport.Requests()) != 1 {
			t.Fatalf("%d requests", len(transport.Requests()))
		}
	})

	t.Run("no retry unless enabled", func(t *testing.T) {
		transport := NewMockTransport(Respond(503, ""), Respond(200, ""))
		client, _ := newTestClient(t, transport)
		if _, err := client.Get(ctx, "x"); !IsStatus(err, 503) || len(transport.Requests()) != 1 {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCircuitBreaker(t *testing.T) {
	ctx := context.Background()
	breaker := WithCircuitBreaker(Breaker{FailureThreshold: 2, OpenFor: 30 * time.Second})

	transport := NewMockTransport(
		Respond(500, ""), Respond(404, ""), // a 4xx is the service answering: the count restarts
		Respond(500, ""), RespondError(io.ErrUnexpectedEOF), // two failures in a row: open
		Respond(502, ""), // the probe fails: open again
		Respond(200, "back"), Respond(200, "closed"),
	)
	client, clk := newTestClient(t, transport, breaker)
	call := func() error { _, err := client.Get(ctx, "x"); return err }

	if !IsStatus(call(), 500) || !IsStatus(call(), 404) || !IsStatus(call(), 500) {
		t.Fatal("the first three calls must reach the service")
	}
	if err := call(); err == nil || errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("the fourth call is the one that opens the circuit: %v", err)
	}

	// Open: nothing is sent.
	sent := len(transport.Requests())
	for range 3 {
		err := call()
		if !errors.Is(err, ErrCircuitOpen) || !strings.Contains(err.Error(), "GET https://api.example.com/v1/x was not sent") {
			t.Fatalf("err = %v", err)
		}
	}
	if len(transport.Requests()) != sent {
		t.Fatal("an open circuit must not send anything")
	}

	// After OpenFor, one probe goes through; it fails, so the circuit
	// stays open for another period.
	clk.Advance(30 * time.Second)
	if !IsStatus(call(), 502) {
		t.Fatal("the probe must be sent")
	}
	if !errors.Is(call(), ErrCircuitOpen) {
		t.Fatal("a failed probe must reopen the circuit")
	}
	clk.Advance(29 * time.Second)
	if !errors.Is(call(), ErrCircuitOpen) {
		t.Fatal("the circuit must stay open for the whole period")
	}

	// The next probe succeeds: closed again.
	clk.Advance(time.Second)
	if err := call(); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if err := call(); err != nil || transport.Remaining() != 0 {
		t.Fatalf("closed: %v, remaining %d", err, transport.Remaining())
	}
}

func TestCircuitBreakerLetsASingleProbeThrough(t *testing.T) {
	release := make(chan struct{})
	var sent atomic.Int32
	transport := NewMockTransport(Respond(500, ""))
	client, clk := newTestClient(t, transport, WithCircuitBreaker(Breaker{FailureThreshold: 1, OpenFor: time.Second}))
	if _, err := client.Get(context.Background(), "x"); !IsStatus(err, 500) {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	// From now on the service answers, slowly.
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent.Add(1)
		<-release
		return Respond(200, "ok")(req)
	})
	const callers = 20
	var wg sync.WaitGroup
	var open, ok atomic.Int32
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Get(context.Background(), "x")
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrCircuitOpen):
				open.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	// Every caller but the probe fails fast, while the probe is in flight.
	deadline := time.Now().Add(5 * time.Second)
	for open.Load() != callers-1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if sent.Load() != 1 || ok.Load() != 1 || open.Load() != callers-1 {
		t.Fatalf("sent %d, ok %d, refused %d", sent.Load(), ok.Load(), open.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCancelledProbeDoesNotCloseNorBlockTheCircuit(t *testing.T) {
	transport := NewMockTransport(Respond(500, ""), Respond(200, "ok"))
	client, clk := newTestClient(t, transport, WithCircuitBreaker(Breaker{FailureThreshold: 1, OpenFor: time.Second}))
	if _, err := client.Get(context.Background(), "x"); !IsStatus(err, 500) {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	// The probe is abandoned by its caller mid-flight.
	ctx, cancel := context.WithCancel(context.Background())
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	})
	if _, err := client.Get(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// Its outcome is unknown: the circuit is still half-open, and the next
	// request is the probe.
	client.http.Transport = transport
	if _, err := client.Get(context.Background(), "x"); err != nil {
		t.Fatalf("the next request must be let through as the probe: %v", err)
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	blocked := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blocked:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(blocked)

	client, err := New(WithBaseURI(server.URL+"/"), WithTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = client.Get(context.Background(), "slow?token=SECRET")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no complete answer after 50ms") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the timeout took %s", elapsed)
	}

	// The per-request timeout overrides the client's.
	started = time.Now()
	if _, err := client.Get(context.Background(), "slow", Timeout(10*time.Millisecond)); err == nil || !strings.Contains(err.Error(), "after 10ms") {
		t.Fatalf("err = %v", err)
	}

	// Cancelled by the caller: its error, as is.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(10 * time.Millisecond); cancel() }()
	if _, err := client.Get(ctx, "slow", Timeout(time.Minute)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// Already cancelled: nothing is sent.
	if _, err := client.Get(ctx, "slow"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestResponseSizeLimitAndRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			io.WriteString(w, strings.Repeat("x", 2000))
		case "/exact":
			io.WriteString(w, strings.Repeat("x", 1000))
		case "/hop":
			http.Redirect(w, r, "/exact", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	}))
	defer server.Close()
	ctx := context.Background()

	client, _ := New(WithBaseURI(server.URL+"/"), WithMaxResponseSize(1000), WithRetry(DefaultRetry))
	client.sleep = func(context.Context, time.Duration) error {
		t.Error("an oversized response must not be retried")
		return nil
	}
	if _, err := client.Get(ctx, "big"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("err = %v", err)
	}
	if resp, err := client.Get(ctx, "exact"); err != nil || len(resp.Body()) != 1000 {
		t.Fatalf("a response of exactly the limit must pass: %v", err)
	}
	// Redirects are followed by default.
	if resp, err := client.Get(ctx, "hop"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("hop: %v", err)
	}

	none, _ := New(WithBaseURI(server.URL+"/"), WithMaxRedirects(0))
	if resp, err := none.Get(ctx, "hop"); err != nil || resp.StatusCode != 302 || resp.Header.Get("Location") != "/exact" {
		t.Fatalf("no redirect: %+v, %v", resp, err)
	}
	two, _ := New(WithBaseURI(server.URL+"/"), WithMaxRedirects(2))
	if _, err := two.Get(ctx, "loop"); err == nil || !strings.Contains(err.Error(), "stopped after 2 redirects") {
		t.Fatalf("loop: %v", err)
	}
	if resp, err := two.Get(ctx, "hop"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("hop within the limit: %v", err)
	}
}

func TestMockTransportFailsWhenTheScriptIsExhausted(t *testing.T) {
	transport := NewMockTransport(Respond(200, "only"))
	client, _ := newTestClient(t, transport)
	if _, err := client.Get(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(context.Background(), "b"); err == nil || !strings.Contains(err.Error(), "no response left for GET /v1/b") {
		t.Fatalf("err = %v", err)
	}
	if _, err := MustNew(WithTransport(NewMockTransport(func(*http.Request) (*http.Response, error) { return nil, nil }))).Get(context.Background(), "https://example.com"); err == nil {
		t.Fatal("a responder returning nothing must be an error")
	}
}

func TestConcurrentUse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fail") == "1" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer server.Close()
	client, err := New(WithBaseURI(server.URL+"/"), WithRetry(Retry{MaxRetries: 1, Delay: time.Millisecond}),
		WithCircuitBreaker(Breaker{FailureThreshold: 1000, OpenFor: time.Second}))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			target := "x"
			if i%4 == 0 {
				target = "x?fail=1"
			}
			_, err := client.Get(context.Background(), target)
			if (i%4 == 0) != IsStatus(err, 503) {
				t.Errorf("request %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
}
