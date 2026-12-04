// Package httpkernel is the Symfony Go equivalent of the HttpKernel
// component: it turns a Request into a Response by dispatching events.
//
// The life of a request is the one Symfony developers know:
//
//	RequestEvent     (kernel.request)   routing, firewall… may short-circuit with a response
//	ControllerEvent  (kernel.controller) the resolved controller may be replaced or wrapped
//	  -> the controller runs
//	ResponseEvent    (kernel.response)  the response may be modified or replaced
//	FinishRequestEvent (kernel.finish_request)
//	TerminateEvent   (kernel.terminate) after the response was sent
//	ExceptionEvent   (kernel.exception) whenever a step returns an error or panics
//
// A controller is a function returning a response or an error; returning an
// error is the Go counterpart of throwing an exception.
package httpkernel

import (
	"errors"
	"fmt"
	"runtime/debug"

	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpfoundation"
)

// Controller handles a request.
// Symfony: a controller action, `public function show(Request $request): Response`.
type Controller func(r *httpfoundation.Request) (*httpfoundation.Response, error)

// RequestType tells a main request from a sub-request.
type RequestType int

const (
	// MainRequest is a request coming from the client.
	MainRequest RequestType = iota + 1
	// SubRequest is a request the application makes to itself (forward).
	SubRequest
)

// ControllerAttribute is the request attribute holding the controller.
// Symfony: "_controller".
const ControllerAttribute = "_controller"

// RequestEvent is dispatched first. A listener calling SetResponse stops the
// propagation and skips the controller. Symfony: kernel.request.
type RequestEvent struct {
	event.Propagation
	Kernel   *HTTPKernel
	Request  *httpfoundation.Request
	Type     RequestType
	response *httpfoundation.Response
}

// SetResponse answers the request without running the controller.
func (e *RequestEvent) SetResponse(r *httpfoundation.Response) {
	e.response = r
	e.StopPropagation()
}

// Response returns the response set by a listener, or nil.
func (e *RequestEvent) Response() *httpfoundation.Response { return e.response }

// IsMainRequest reports whether the event is for the main request.
func (e *RequestEvent) IsMainRequest() bool { return e.Type == MainRequest }

// ControllerEvent is dispatched once the controller is resolved. Listeners
// may replace Controller, typically to wrap it. Symfony: kernel.controller.
type ControllerEvent struct {
	Kernel     *HTTPKernel
	Request    *httpfoundation.Request
	Type       RequestType
	Controller Controller
}

// ResponseEvent is dispatched before the response is returned. Listeners may
// modify or replace Response. Symfony: kernel.response.
type ResponseEvent struct {
	Kernel   *HTTPKernel
	Request  *httpfoundation.Request
	Type     RequestType
	Response *httpfoundation.Response
}

// IsMainRequest reports whether the event is for the main request.
func (e *ResponseEvent) IsMainRequest() bool { return e.Type == MainRequest }

// FinishRequestEvent is dispatched when the handling of a request is over,
// successfully or not. Symfony: kernel.finish_request.
type FinishRequestEvent struct {
	Kernel  *HTTPKernel
	Request *httpfoundation.Request
	Type    RequestType
}

// TerminateEvent is dispatched after the response was sent to the client,
// for slow work that must not delay it. Symfony: kernel.terminate.
type TerminateEvent struct {
	Kernel   *HTTPKernel
	Request  *httpfoundation.Request
	Response *httpfoundation.Response
}

// ExceptionEvent is dispatched when handling a request fails. A listener
// turns the error into a response with SetResponse, or replaces it with
// SetError. Symfony: kernel.exception.
type ExceptionEvent struct {
	event.Propagation
	Kernel   *HTTPKernel
	Request  *httpfoundation.Request
	Type     RequestType
	err      error
	response *httpfoundation.Response
	// AllowCustomStatus keeps the status of the response set by the
	// listener instead of forcing the one of the error (for instance to
	// answer 200 on purpose). Symfony: allowCustomResponseCode().
	AllowCustomStatus bool
}

// Err returns the error being handled.
func (e *ExceptionEvent) Err() error { return e.err }

// SetError replaces the error being handled.
func (e *ExceptionEvent) SetError(err error) { e.err = err }

// SetResponse sets the response to send for this error and stops the
// propagation.
func (e *ExceptionEvent) SetResponse(r *httpfoundation.Response) {
	e.response = r
	e.StopPropagation()
}

// Response returns the response set by a listener, or nil.
func (e *ExceptionEvent) Response() *httpfoundation.Response { return e.response }

// ControllerResolver finds the controller of a request.
// Symfony: ControllerResolverInterface.
type ControllerResolver interface {
	Controller(r *httpfoundation.Request) (Controller, error)
}

// AttributeResolver is the default resolver: it reads the controller the
// router stored in the "_controller" request attribute.
type AttributeResolver struct{}

// Controller implements ControllerResolver.
func (AttributeResolver) Controller(r *httpfoundation.Request) (Controller, error) {
	switch c := r.Attributes.Get(ControllerAttribute).(type) {
	case Controller:
		if c == nil {
			break
		}
		return c, nil
	case func(*httpfoundation.Request) (*httpfoundation.Response, error):
		if c == nil {
			break
		}
		return c, nil
	case nil:
	default:
		return nil, fmt.Errorf("the %q attribute holds a %T, which is not a controller: expected func(*httpfoundation.Request) (*httpfoundation.Response, error)", ControllerAttribute, c)
	}
	return nil, NotFound(fmt.Sprintf("Unable to find the controller for path %q. The route is wrongly configured.", r.PathInfo()))
}

// HTTPKernel handles requests. It is safe for concurrent use.
// Symfony: HttpKernel.
type HTTPKernel struct {
	dispatcher *event.Dispatcher
	resolver   ControllerResolver
}

// New returns a kernel dispatching its events on dispatcher. A nil resolver
// means [AttributeResolver].
func New(dispatcher *event.Dispatcher, resolver ControllerResolver) *HTTPKernel {
	if resolver == nil {
		resolver = AttributeResolver{}
	}
	return &HTTPKernel{dispatcher: dispatcher, resolver: resolver}
}

// Dispatcher returns the event dispatcher of the kernel.
func (k *HTTPKernel) Dispatcher() *event.Dispatcher { return k.dispatcher }

// Handle turns a request into a response.
//
// Errors and panics raised along the way are given to the ExceptionEvent
// listeners; Handle only returns an error when no listener converted it into
// a response, in which case the caller must answer with a generic 500.
// Symfony: HttpKernelInterface::handle().
func (k *HTTPKernel) Handle(r *httpfoundation.Request, typ RequestType) (*httpfoundation.Response, error) {
	resp, err := k.guard(func() (*httpfoundation.Response, error) { return k.handleRaw(r, typ) })
	if err == nil {
		return resp, nil
	}
	resp, err = k.guard(func() (*httpfoundation.Response, error) { return k.handleError(r, typ, err) })
	if err != nil {
		k.finish(r, typ)
		return nil, err
	}
	return resp, nil
}

// guard converts a panic into a *PanicError.
func (k *HTTPKernel) guard(fn func() (*httpfoundation.Response, error)) (resp *httpfoundation.Response, err error) {
	defer func() {
		if v := recover(); v != nil {
			resp, err = nil, &PanicError{Value: v, Stack: debug.Stack()}
		}
	}()
	return fn()
}

func (k *HTTPKernel) handleRaw(r *httpfoundation.Request, typ RequestType) (*httpfoundation.Response, error) {
	requestEvent := &RequestEvent{Kernel: k, Request: r, Type: typ}
	if err := event.Dispatch(k.dispatcher, requestEvent); err != nil {
		return nil, err
	}
	if requestEvent.response != nil {
		return k.filterResponse(requestEvent.response, r, typ)
	}

	controller, err := k.resolver.Controller(r)
	if err != nil {
		return nil, err
	}
	controllerEvent := &ControllerEvent{Kernel: k, Request: r, Type: typ, Controller: controller}
	if err := event.Dispatch(k.dispatcher, controllerEvent); err != nil {
		return nil, err
	}
	if controllerEvent.Controller == nil {
		return nil, errors.New("a kernel.controller listener removed the controller")
	}

	resp, err := controllerEvent.Controller(r)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("the controller must return a response or an error, it returned (nil, nil); did you forget a return statement?")
	}
	return k.filterResponse(resp, r, typ)
}

func (k *HTTPKernel) filterResponse(resp *httpfoundation.Response, r *httpfoundation.Request, typ RequestType) (*httpfoundation.Response, error) {
	responseEvent := &ResponseEvent{Kernel: k, Request: r, Type: typ, Response: resp}
	if err := event.Dispatch(k.dispatcher, responseEvent); err != nil {
		return nil, err
	}
	if responseEvent.Response == nil {
		return nil, errors.New("a kernel.response listener removed the response")
	}
	k.finish(r, typ)
	return responseEvent.Response, nil
}

func (k *HTTPKernel) finish(r *httpfoundation.Request, typ RequestType) {
	// A failing finish_request listener must not hide the response.
	defer func() { _ = recover() }()
	_ = event.Dispatch(k.dispatcher, &FinishRequestEvent{Kernel: k, Request: r, Type: typ})
}

func (k *HTTPKernel) handleError(r *httpfoundation.Request, typ RequestType, cause error) (*httpfoundation.Response, error) {
	exceptionEvent := &ExceptionEvent{Kernel: k, Request: r, Type: typ, err: cause}
	if err := event.Dispatch(k.dispatcher, exceptionEvent); err != nil {
		// The error handling itself failed: report both.
		return nil, errors.Join(err, cause)
	}
	cause = exceptionEvent.err
	resp := exceptionEvent.response
	if resp == nil {
		return nil, cause
	}

	// Unless the listener explicitly asked for it, an error never yields a
	// success status.
	if !exceptionEvent.AllowCustomStatus && !resp.IsClientError() && !resp.IsServerError() && !resp.IsRedirect() {
		status, header := StatusOf(cause)
		resp.StatusCode = status
		for name, values := range header {
			resp.Header[name] = append([]string(nil), values...)
		}
	}

	// A listener failing on the error response must not start a loop: the
	// second failure is returned to the caller.
	return k.filterResponse(resp, r, typ)
}

// Terminate dispatches the TerminateEvent. Call it once the response has
// been sent. Panics and errors of the listeners are returned, never raised.
// Symfony: TerminableInterface::terminate().
func (k *HTTPKernel) Terminate(r *httpfoundation.Request, resp *httpfoundation.Response) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &PanicError{Value: v, Stack: debug.Stack()}
		}
	}()
	return event.Dispatch(k.dispatcher, &TerminateEvent{Kernel: k, Request: r, Response: resp})
}
