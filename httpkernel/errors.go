package httpkernel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// StatusCoder is implemented by errors that map to an HTTP status.
// Symfony: HttpExceptionInterface. Any error type of the application can
// implement it; the kernel finds it anywhere in the error chain.
type StatusCoder interface {
	error
	StatusCode() int
}

// HeaderProvider is implemented by errors that add headers to the error
// response (Allow, Retry-After, WWW-Authenticate…).
type HeaderProvider interface {
	Headers() http.Header
}

// HTTPError is an error carrying an HTTP status. Symfony: HttpException and
// its subclasses, built here with [NotFound], [AccessDenied], [BadRequest]…
//
// Returning one from a controller is the Go counterpart of throwing the PHP
// exception:
//
//	return nil, httpkernel.NotFound("The post does not exist")
type HTTPError struct {
	Status  int
	Message string
	Header  http.Header
	Err     error // optional cause
}

func (e *HTTPError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Err != nil {
		return msg + ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the cause.
func (e *HTTPError) Unwrap() error { return e.Err }

// StatusCode implements StatusCoder.
func (e *HTTPError) StatusCode() int { return e.Status }

// Headers implements HeaderProvider.
func (e *HTTPError) Headers() http.Header { return e.Header }

// WithHeader adds a header to the error response.
func (e *HTTPError) WithHeader(name, value string) *HTTPError {
	if e.Header == nil {
		e.Header = http.Header{}
	}
	e.Header.Set(name, value)
	return e
}

func first(errs []error) error {
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// NewHTTPError creates an error for any status.
func NewHTTPError(status int, message string, cause ...error) *HTTPError {
	return &HTTPError{Status: status, Message: message, Err: first(cause)}
}

// BadRequest is a 400. Symfony: BadRequestHttpException.
func BadRequest(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusBadRequest, message, cause...)
}

// Unauthorized is a 401 with its WWW-Authenticate challenge.
// Symfony: UnauthorizedHttpException.
func Unauthorized(challenge, message string, cause ...error) *HTTPError {
	e := NewHTTPError(http.StatusUnauthorized, message, cause...)
	if challenge != "" {
		e.WithHeader("WWW-Authenticate", challenge)
	}
	return e
}

// AccessDenied is a 403. Symfony: AccessDeniedHttpException.
func AccessDenied(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusForbidden, message, cause...)
}

// NotFound is a 404. Symfony: NotFoundHttpException.
func NotFound(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusNotFound, message, cause...)
}

// MethodNotAllowed is a 405 with its Allow header.
// Symfony: MethodNotAllowedHttpException.
func MethodNotAllowed(allowed []string, message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusMethodNotAllowed, message, cause...).
		WithHeader("Allow", strings.ToUpper(strings.Join(allowed, ", ")))
}

// Conflict is a 409. Symfony: ConflictHttpException.
func Conflict(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusConflict, message, cause...)
}

// Gone is a 410. Symfony: GoneHttpException.
func Gone(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusGone, message, cause...)
}

// PayloadTooLarge is a 413.
func PayloadTooLarge(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusRequestEntityTooLarge, message, cause...)
}

// UnsupportedMediaType is a 415. Symfony: UnsupportedMediaTypeHttpException.
func UnsupportedMediaType(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusUnsupportedMediaType, message, cause...)
}

// UnprocessableEntity is a 422. Symfony: UnprocessableEntityHttpException.
func UnprocessableEntity(message string, cause ...error) *HTTPError {
	return NewHTTPError(http.StatusUnprocessableEntity, message, cause...)
}

// TooManyRequests is a 429 with an optional Retry-After.
// Symfony: TooManyRequestsHttpException.
func TooManyRequests(retryAfter time.Duration, message string, cause ...error) *HTTPError {
	e := NewHTTPError(http.StatusTooManyRequests, message, cause...)
	if retryAfter > 0 {
		e.WithHeader("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
	}
	return e
}

// ServiceUnavailable is a 503 with an optional Retry-After.
// Symfony: ServiceUnavailableHttpException.
func ServiceUnavailable(retryAfter time.Duration, message string, cause ...error) *HTTPError {
	e := NewHTTPError(http.StatusServiceUnavailable, message, cause...)
	if retryAfter > 0 {
		e.WithHeader("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
	}
	return e
}

// StatusOf returns the HTTP status and headers an error maps to: those of
// the first [StatusCoder] in its chain, 413 for a body over the size limit,
// otherwise 500.
func StatusOf(err error) (int, http.Header) {
	var coder StatusCoder
	if errors.As(err, &coder) {
		status := coder.StatusCode()
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}
		var header http.Header
		var provider HeaderProvider
		if errors.As(err, &provider) {
			header = provider.Headers()
		}
		return status, header
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, nil
	}
	return http.StatusInternalServerError, nil
}

// PanicError is the error the kernel builds from a panic raised by a
// controller or a listener. It keeps the stack of the panic for the debug
// error page and the logs.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("panic: %v", e.Value) }

// Unwrap returns the panic value when it is an error.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}
