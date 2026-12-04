package security_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

func TestAuthenticationErrorKinds(t *testing.T) {
	cause := errors.New("connection refused")
	sentinels := []error{
		security.ErrUserNotFound,
		security.ErrBadCredentials,
		security.ErrTooManyLoginAttempts,
		security.ErrAccountStatus,
	}

	tests := []struct {
		name       string
		err        *security.AuthenticationError
		messageKey string
		kind       error // the only kind sentinel it matches, nil for none
	}{
		{"bad credentials", security.NewBadCredentialsError(), security.MessageInvalidCredentials, security.ErrBadCredentials},
		{"user not found", security.NewUserNotFoundError("alice"), security.MessageInvalidCredentials, security.ErrUserNotFound},
		{"custom message", security.NewCustomUserMessageError("Please confirm your e-mail."), "Please confirm your e-mail.", nil},
		{"custom message empty", security.NewCustomUserMessageError(""), security.MessageAuthenticationFailed, nil},
		{"too many attempts", security.NewTooManyLoginAttemptsError(), security.MessageTooManyLoginAttempts, security.ErrTooManyLoginAttempts},
		{"account status", security.NewAccountStatusError(security.MessageAccountLocked), security.MessageAccountLocked, security.ErrAccountStatus},
		{"account status hidden", security.NewAccountStatusError(""), security.MessageInvalidCredentials, security.ErrAccountStatus},
		{"generic", security.NewAuthenticationError("ldap bind failed", cause), security.MessageAuthenticationFailed, nil},
		{"generic without message", security.NewAuthenticationError("", nil), security.MessageAuthenticationFailed, nil},
		{"zero value", &security.AuthenticationError{}, security.MessageAuthenticationFailed, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.MessageKey(); got != tt.messageKey {
				t.Errorf("MessageKey() = %q, want %q", got, tt.messageKey)
			}
			if tt.err.Error() == "" {
				t.Error("Error() is empty")
			}
			if !errors.Is(tt.err, security.ErrAuthentication) {
				t.Error("does not match ErrAuthentication")
			}
			for _, sentinel := range sentinels {
				if got, want := errors.Is(tt.err, sentinel), sentinel == tt.kind; got != want {
					t.Errorf("errors.Is(err, %v) = %t, want %t", sentinel, got, want)
				}
			}

			wrapped := fmt.Errorf("login: %w", tt.err)
			var target *security.AuthenticationError
			if !errors.As(wrapped, &target) || target != tt.err {
				t.Error("errors.As does not find the wrapped AuthenticationError")
			}
			if got := security.SafeMessage(wrapped); got != tt.messageKey {
				t.Errorf("SafeMessage(wrapped) = %q, want %q", got, tt.messageKey)
			}
		})
	}
}

func TestAuthenticationErrorDoesNotEnumerateUsers(t *testing.T) {
	notFound := security.NewUserNotFoundError("alice@example.com")
	badCredentials := security.NewBadCredentialsError()

	if notFound.MessageKey() != badCredentials.MessageKey() {
		t.Fatalf("public messages differ: %q vs %q", notFound.MessageKey(), badCredentials.MessageKey())
	}
	if strings.Contains(notFound.Error(), "alice") {
		t.Errorf("Error() leaks the submitted identifier: %q", notFound.Error())
	}
	if got := notFound.UserIdentifier(); got != "alice@example.com" {
		t.Errorf("UserIdentifier() = %q", got)
	}
	if got := badCredentials.UserIdentifier(); got != "" {
		t.Errorf("UserIdentifier() of bad credentials = %q, want empty", got)
	}

	// A generic error wrapping "user not found" must stay indistinguishable.
	wrapped := security.NewAuthenticationError("loading user", security.NewUserNotFoundError("bob"))
	if got := wrapped.MessageKey(); got != security.MessageInvalidCredentials {
		t.Errorf("MessageKey() of generic error wrapping user-not-found = %q", got)
	}
	if !errors.Is(wrapped, security.ErrUserNotFound) {
		t.Error("generic error does not unwrap to ErrUserNotFound")
	}
}

func TestAuthenticationErrorCause(t *testing.T) {
	cause := errors.New("connection refused")
	err := security.NewAuthenticationError("ldap bind failed", cause)

	if !errors.Is(err, cause) || errors.Unwrap(err) != cause {
		t.Error("cause is not unwrapped")
	}
	if got, want := err.Error(), "ldap bind failed: connection refused"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if strings.Contains(err.MessageKey(), "ldap") || strings.Contains(err.MessageKey(), "refused") {
		t.Errorf("MessageKey() leaks internals: %q", err.MessageKey())
	}
	if security.NewBadCredentialsError().Unwrap() != nil {
		t.Error("Unwrap() without cause is not nil")
	}
}

func TestAuthenticationErrorNilReceiver(t *testing.T) {
	var err *security.AuthenticationError
	if err.MessageKey() != security.MessageAuthenticationFailed {
		t.Errorf("MessageKey() = %q", err.MessageKey())
	}
	if err.Error() == "" || err.UserIdentifier() != "" || err.Unwrap() != nil || err.Is(security.ErrAuthentication) {
		t.Error("nil receiver is not handled")
	}
}

func TestAccessDeniedError(t *testing.T) {
	tests := []struct {
		name string
		err  *security.AccessDeniedError
		want string
	}{
		{"default message", security.NewAccessDeniedError(""), "Access Denied."},
		{"custom message", security.NewAccessDeniedError("Only the author can edit."), "Only the author can edit."},
		{"zero value", &security.AccessDeniedError{}, "Access Denied."},
		{"nil", nil, "Access Denied."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}

	err := security.NewAccessDeniedError("")
	err.Attributes = []string{"POST_EDIT"}
	err.Subject = struct{ Secret string }{"s3cret"}
	if strings.Contains(err.Error(), "POST_EDIT") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Error() leaks attributes or subject: %q", err.Error())
	}
	wrapped := fmt.Errorf("controller: %w", err)
	if !errors.Is(wrapped, security.ErrAccessDenied) {
		t.Error("does not match ErrAccessDenied")
	}
	if errors.Is(wrapped, security.ErrAuthentication) {
		t.Error("an access denied error is not an authentication error")
	}
	var target *security.AccessDeniedError
	if !errors.As(wrapped, &target) || target.Attributes[0] != "POST_EDIT" {
		t.Error("errors.As does not find the AccessDeniedError")
	}
}

func TestSafeMessage(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"bare user not found", security.ErrUserNotFound, security.MessageInvalidCredentials},
		{"wrapped bare user not found", fmt.Errorf("sql: %w", security.ErrUserNotFound), security.MessageInvalidCredentials},
		{"bare bad credentials", security.ErrBadCredentials, security.MessageInvalidCredentials},
		{"access denied", security.NewAccessDeniedError("internal reason"), security.MessageAccessDenied},
		{"foreign error", errors.New("pq: password authentication failed for user admin"), security.MessageAuthenticationFailed},
		{"too many attempts", security.NewTooManyLoginAttemptsError(), security.MessageTooManyLoginAttempts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := security.SafeMessage(tt.err); got != tt.want {
				t.Errorf("SafeMessage() = %q, want %q", got, tt.want)
			}
		})
	}
}
