package httpkernel

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpfoundation"
)

func newRequest(controller any) *httpfoundation.Request {
	r := httpfoundation.NewRequest(httptest.NewRequest("GET", "/hello", nil))
	if controller != nil {
		r.Attributes.Set(ControllerAttribute, controller)
	}
	return r
}

func ok(body string) Controller {
	return func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		return httpfoundation.NewResponse(body), nil
	}
}

// renderErrors is a minimal kernel.exception listener.
func renderErrors(d *event.Dispatcher) {
	event.Listen(d, func(e *ExceptionEvent) error {
		e.SetResponse(httpfoundation.NewResponse("error: " + e.Err().Error()))
		return nil
	})
}

func TestHandleDispatchesEventsInOrder(t *testing.T) {
	d := event.NewDispatcher()
	var trail []string
	event.Listen(d, func(e *RequestEvent) error {
		trail = append(trail, fmt.Sprintf("request(main=%v)", e.IsMainRequest()))
		return nil
	})
	event.Listen(d, func(e *ControllerEvent) error {
		trail = append(trail, "controller")
		inner := e.Controller
		e.Controller = func(r *httpfoundation.Request) (*httpfoundation.Response, error) {
			resp, err := inner(r)
			if resp != nil {
				resp.SetContent(string(resp.Content()) + "+wrapped")
			}
			return resp, err
		}
		return nil
	})
	event.Listen(d, func(e *ResponseEvent) error {
		trail = append(trail, "response")
		e.Response.Header.Set("X-Listener", "1")
		return nil
	})
	event.Listen(d, func(*FinishRequestEvent) error { trail = append(trail, "finish"); return nil })
	event.Listen(d, func(*TerminateEvent) error { trail = append(trail, "terminate"); return nil })

	k := New(d, nil)
	// A plain func is accepted as well as the named Controller type.
	plain := func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		return httpfoundation.NewResponse("hi"), nil
	}
	r := newRequest(plain)
	resp, err := k.Handle(r, MainRequest)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Content()) != "hi+wrapped" || resp.Header.Get("X-Listener") != "1" {
		t.Fatalf("unexpected response %q %v", resp.Content(), resp.Header)
	}
	if err := k.Terminate(r, resp); err != nil {
		t.Fatal(err)
	}
	want := "request(main=true),controller,response,finish,terminate"
	if got := strings.Join(trail, ","); got != want {
		t.Fatalf("trail = %s, want %s", got, want)
	}
}

func TestRequestListenerShortCircuits(t *testing.T) {
	d := event.NewDispatcher()
	later, filtered := false, false
	event.Listen(d, func(e *RequestEvent) error {
		e.SetResponse(httpfoundation.NewResponse("maintenance", 503))
		return nil
	}, event.Priority(10))
	event.Listen(d, func(*RequestEvent) error { later = true; return nil })
	event.Listen(d, func(*ResponseEvent) error { filtered = true; return nil })

	called := false
	resp, err := New(d, nil).Handle(newRequest(Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		called = true
		return nil, nil
	})), MainRequest)
	if err != nil || resp.StatusCode != 503 {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if called || later || !filtered {
		t.Fatalf("called=%v later=%v filtered=%v", called, later, filtered)
	}
}

func TestErrorsBecomeResponsesWithTheRightStatus(t *testing.T) {
	type custom struct{ error }
	tests := []struct {
		name       string
		controller any
		wantStatus int
		wantBody   string
		wantHeader [2]string
	}{
		{"http error", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, NotFound("no such post")
		}), 404, "error: no such post", [2]string{}},
		{"wrapped http error keeps its status", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, fmt.Errorf("loading: %w", MethodNotAllowed([]string{"get", "post"}, "nope"))
		}), 405, "error: loading: nope", [2]string{"Allow", "GET, POST"}},
		{"plain error is a 500", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, custom{errors.New("db down")}
		}), 500, "error: db down", [2]string{}},
		{"panic is a 500", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			var m map[string]int
			m["x"] = 1
			return nil, nil
		}), 500, "error: panic: assignment to entry in nil map", [2]string{}},
		{"nil response", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, nil
		}), 500, "did you forget a return statement", [2]string{}},
		{"no controller", nil, 404, "Unable to find the controller", [2]string{}},
		{"not a controller", "BlogController::index", 500, "not a controller", [2]string{}},
		{"retry-after", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, TooManyRequests(90*time.Second, "slow down")
		}), 429, "slow down", [2]string{"Retry-After", "90"}},
		{"body too large", Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return nil, fmt.Errorf("reading: %w", &http.MaxBytesError{Limit: 1})
		}), 413, "reading", [2]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := event.NewDispatcher()
			renderErrors(d)
			finished := 0
			event.Listen(d, func(*FinishRequestEvent) error { finished++; return nil })
			resp, err := New(d, nil).Handle(newRequest(tt.controller), MainRequest)
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			if !strings.Contains(string(resp.Content()), tt.wantBody) {
				t.Fatalf("body = %q, want it to contain %q", resp.Content(), tt.wantBody)
			}
			if tt.wantHeader[0] != "" && resp.Header.Get(tt.wantHeader[0]) != tt.wantHeader[1] {
				t.Fatalf("header %s = %q", tt.wantHeader[0], resp.Header.Get(tt.wantHeader[0]))
			}
			if finished != 1 {
				t.Fatalf("finish_request dispatched %d times", finished)
			}
		})
	}
}

func TestUnhandledErrorIsReturned(t *testing.T) {
	boom := errors.New("boom")
	d := event.NewDispatcher()
	finished := 0
	event.Listen(d, func(*FinishRequestEvent) error { finished++; return nil })
	_, err := New(d, nil).Handle(newRequest(Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		return nil, boom
	})), MainRequest)
	if !errors.Is(err, boom) || finished != 1 {
		t.Fatalf("err = %v, finished = %d", err, finished)
	}

	// Panic with no exception listener: surfaced with its stack.
	_, err = New(event.NewDispatcher(), nil).Handle(newRequest(Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		panic(boom)
	})), MainRequest)
	var pe *PanicError
	if !errors.As(err, &pe) || !errors.Is(err, boom) || !strings.Contains(string(pe.Stack), "kernel_test.go") {
		t.Fatalf("err = %v", err)
	}
}

func TestExceptionListenerBehaviours(t *testing.T) {
	failing := Controller(func(*httpfoundation.Request) (*httpfoundation.Response, error) {
		return nil, AccessDenied("no")
	})

	t.Run("custom status allowed", func(t *testing.T) {
		d := event.NewDispatcher()
		event.Listen(d, func(e *ExceptionEvent) error {
			e.AllowCustomStatus = true
			e.SetResponse(httpfoundation.NewResponse("fine", 200))
			return nil
		})
		resp, err := New(d, nil).Handle(newRequest(failing), MainRequest)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
	})
	t.Run("redirect kept", func(t *testing.T) {
		d := event.NewDispatcher()
		event.Listen(d, func(e *ExceptionEvent) error {
			e.SetResponse(httpfoundation.NewRedirectResponse("/login"))
			return nil
		})
		resp, _ := New(d, nil).Handle(newRequest(failing), MainRequest)
		if resp.StatusCode != 302 {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	})
	t.Run("error replaced", func(t *testing.T) {
		d := event.NewDispatcher()
		event.Listen(d, func(e *ExceptionEvent) error {
			e.SetError(NotFound("hidden"))
			return nil
		}, event.Priority(1))
		renderErrors(d)
		resp, _ := New(d, nil).Handle(newRequest(failing), MainRequest)
		if resp.StatusCode != 404 {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	})
	t.Run("failing exception listener reports both errors", func(t *testing.T) {
		d := event.NewDispatcher()
		broken := errors.New("renderer broken")
		event.Listen(d, func(*ExceptionEvent) error { return broken })
		_, err := New(d, nil).Handle(newRequest(failing), MainRequest)
		var he *HTTPError
		if !errors.Is(err, broken) || !errors.As(err, &he) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("response listener failing on the error response does not loop", func(t *testing.T) {
		d := event.NewDispatcher()
		renderErrors(d)
		calls := 0
		event.Listen(d, func(*ResponseEvent) error { calls++; return errors.New("response listener broken") })
		_, err := New(d, nil).Handle(newRequest(ok("x")), MainRequest)
		if err == nil || calls != 2 {
			t.Fatalf("err = %v, calls = %d", err, calls)
		}
	})
}

func TestTerminateNeverPanics(t *testing.T) {
	d := event.NewDispatcher()
	event.Listen(d, func(*TerminateEvent) error { panic("late") })
	err := New(d, nil).Terminate(newRequest(nil), httpfoundation.NewResponse(""))
	var pe *PanicError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v", err)
	}
}

func TestStatusOf(t *testing.T) {
	if s, _ := StatusOf(NewHTTPError(200, "weird")); s != 500 {
		t.Fatalf("a non-error status must be coerced to 500, got %d", s)
	}
	e := Unauthorized(`Bearer realm="api"`, "")
	if s, h := StatusOf(e); s != 401 || h.Get("WWW-Authenticate") == "" || e.Error() != "Unauthorized" {
		t.Fatalf("got %d %v %q", s, h, e.Error())
	}
	if s, _ := StatusOf(ServiceUnavailable(0, "x", errors.New("cause"))); s != 503 {
		t.Fatal(s)
	}
}
