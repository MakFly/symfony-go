package httpclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// Responder answers one request of a [MockTransport].
type Responder func(req *http.Request) (*http.Response, error)

// RecordedRequest is a request a [MockTransport] received.
type RecordedRequest struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

// MockTransport is a transport that sends nothing: it answers each request
// with the next responder of its script and records what it received.
// Symfony: MockHttpClient.
//
//	transport := httpclient.NewMockTransport(
//		httpclient.Respond(503, ""),
//		httpclient.RespondJSON(200, map[string]any{"id": "ch_1"}),
//	)
//	client, _ := httpclient.New(httpclient.WithTransport(transport), …)
//
// A request arriving after the script is exhausted fails: a test never
// reaches the network by accident.
type MockTransport struct {
	mu         sync.Mutex
	responders []Responder
	requests   []RecordedRequest
}

// NewMockTransport returns a transport answering with responders, in order.
func NewMockTransport(responders ...Responder) *MockTransport {
	return &MockTransport{responders: responders}
}

// RoundTrip implements http.RoundTripper.
func (m *MockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		body = data
	}
	m.mu.Lock()
	m.requests = append(m.requests, RecordedRequest{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: body})
	var responder Responder
	if len(m.responders) > 0 {
		responder, m.responders = m.responders[0], m.responders[1:]
	}
	m.mu.Unlock()

	if responder == nil {
		return nil, fmt.Errorf("httpclient: MockTransport has no response left for %s %s", req.Method, req.URL.Path)
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	res, err := responder(req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("httpclient: the responder returned neither a response nor an error")
	}
	res.Request = req
	return res, nil
}

// Requests returns the requests received so far.
func (m *MockTransport) Requests() []RecordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]RecordedRequest(nil), m.requests...)
}

// Remaining returns how many responders were not used: a test usually
// expects 0 at its end.
func (m *MockTransport) Remaining() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.responders)
}

// Respond answers with a status and a body; headers are given as pairs.
// Symfony: MockResponse.
func Respond(status int, body string, headers ...string) Responder {
	return func(*http.Request) (*http.Response, error) {
		header := http.Header{}
		for i := 0; i+1 < len(headers); i += 2 {
			header.Add(headers[i], headers[i+1])
		}
		return &http.Response{
			StatusCode: status,
			Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header:        header,
			Body:          io.NopCloser(bytes.NewReader([]byte(body))),
			ContentLength: int64(len(body)),
		}, nil
	}
}

// RespondJSON answers with v encoded as JSON.
func RespondJSON(status int, v any, headers ...string) Responder {
	data, err := json.Marshal(v)
	if err != nil {
		return RespondError(fmt.Errorf("httpclient: cannot encode the mock response: %w", err))
	}
	return Respond(status, string(data), append([]string{"Content-Type", "application/json"}, headers...)...)
}

// RespondError fails the request as a broken connection would.
func RespondError(err error) Responder {
	return func(*http.Request) (*http.Response, error) { return nil, err }
}
