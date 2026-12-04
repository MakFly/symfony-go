package security

import "errors"

// Public messages, safe to show to an end user. They match the message keys of
// Symfony's security exceptions so existing translations can be reused.
const (
	// MessageInvalidCredentials is the public message of bad credentials and,
	// by default, of unknown users (Symfony: BadCredentialsException).
	MessageInvalidCredentials = "Invalid credentials."
	// MessageAuthenticationFailed is the generic public message
	// (Symfony: AuthenticationException).
	MessageAuthenticationFailed = "An authentication exception occurred."
	// MessageTooManyLoginAttempts is the public message of a throttled login
	// (Symfony: TooManyLoginAttemptsAuthenticationException).
	MessageTooManyLoginAttempts = "Too many failed login attempts, please try again later."
	// MessageAccessDenied is the default message of [AccessDeniedError]
	// (Symfony: AccessDeniedException).
	MessageAccessDenied = "Access Denied."

	// MessageAccountDisabled is a ready-made message for [NewAccountStatusError]
	// (Symfony: DisabledException).
	MessageAccountDisabled = "Account is disabled."
	// MessageAccountLocked is a ready-made message for [NewAccountStatusError]
	// (Symfony: LockedException).
	MessageAccountLocked = "Account is locked."
	// MessageAccountExpired is a ready-made message for [NewAccountStatusError]
	// (Symfony: AccountExpiredException).
	MessageAccountExpired = "Account has expired."
	// MessageCredentialsExpired is a ready-made message for
	// [NewAccountStatusError] (Symfony: CredentialsExpiredException).
	MessageCredentialsExpired = "Credentials have expired."
)

// Sentinel errors identifying the kind of a failure with [errors.Is].
var (
	// ErrAuthentication matches every [*AuthenticationError]
	// (Symfony: AuthenticationException).
	ErrAuthentication = errors.New("security: authentication failed")
	// ErrUserNotFound is returned, possibly wrapped, by a [UserProvider] that
	// does not know the identifier (Symfony: UserNotFoundException).
	ErrUserNotFound = errors.New("security: user not found")
	// ErrBadCredentials matches errors built by [NewBadCredentialsError]
	// (Symfony: BadCredentialsException).
	ErrBadCredentials = errors.New("security: bad credentials")
	// ErrTooManyLoginAttempts matches errors built by
	// [NewTooManyLoginAttemptsError].
	ErrTooManyLoginAttempts = errors.New("security: too many failed login attempts")
	// ErrAccountStatus matches errors built by [NewAccountStatusError]
	// (Symfony: AccountStatusException).
	ErrAccountStatus = errors.New("security: account status check failed")
	// ErrUnsupportedUser is returned by a [PasswordUpgrader] that does not
	// manage the given user (Symfony: UnsupportedUserException).
	ErrUnsupportedUser = errors.New("security: unsupported user")
	// ErrAccessDenied matches every [*AccessDeniedError].
	ErrAccessDenied = errors.New("security: access denied")
)

// AuthenticationError is the error returned when authentication fails
// (Symfony: AuthenticationException and its subclasses).
//
// It carries two messages: Error() for logs and [AuthenticationError.MessageKey]
// for end users. Neither ever contains password material; the identifier that
// was submitted is only available through [AuthenticationError.UserIdentifier].
//
// Use [errors.Is] with [ErrAuthentication], [ErrUserNotFound],
// [ErrBadCredentials], [ErrTooManyLoginAttempts] or [ErrAccountStatus] to tell
// the kinds apart. The zero value is a generic authentication failure.
type AuthenticationError struct {
	kind       error
	message    string
	messageKey string
	identifier string
	cause      error
}

// NewBadCredentialsError reports wrong credentials
// (Symfony: BadCredentialsException). Its public message is
// [MessageInvalidCredentials].
func NewBadCredentialsError() *AuthenticationError {
	return &AuthenticationError{
		kind:       ErrBadCredentials,
		message:    ErrBadCredentials.Error(),
		messageKey: MessageInvalidCredentials,
	}
}

// NewUserNotFoundError reports that no user matches identifier
// (Symfony: UserNotFoundException). It matches [ErrUserNotFound].
//
// To prevent user enumeration its public message is the same as
// [NewBadCredentialsError], and the identifier is kept out of Error(): people
// regularly type their password in the login field. A caller that really wants
// to log it can read [AuthenticationError.UserIdentifier].
func NewUserNotFoundError(identifier string) *AuthenticationError {
	return &AuthenticationError{
		kind:       ErrUserNotFound,
		message:    ErrUserNotFound.Error(),
		messageKey: MessageInvalidCredentials,
		identifier: identifier,
	}
}

// NewCustomUserMessageError reports a failure whose message is written by the
// application and is safe to display
// (Symfony: CustomUserMessageAuthenticationException). An empty message falls
// back to [MessageAuthenticationFailed].
func NewCustomUserMessageError(message string) *AuthenticationError {
	return &AuthenticationError{message: message, messageKey: message}
}

// NewTooManyLoginAttemptsError reports a throttled login
// (Symfony: TooManyLoginAttemptsAuthenticationException).
func NewTooManyLoginAttemptsError() *AuthenticationError {
	return &AuthenticationError{
		kind:       ErrTooManyLoginAttempts,
		message:    ErrTooManyLoginAttempts.Error(),
		messageKey: MessageTooManyLoginAttempts,
	}
}

// NewAccountStatusError reports that the account exists but may not log in:
// disabled, locked, expired...
// (Symfony: CustomUserMessageAccountStatusException). It is typically returned
// by a [UserChecker].
//
// message is shown to the end user as is; the Message* constants of this
// package provide Symfony's wording. Showing an account status confirms that
// the account exists: return such an error from [UserChecker.CheckPostAuth],
// which runs after the credentials were verified, or pass an empty message to
// expose [MessageInvalidCredentials] instead (what Symfony does for account
// status exceptions when hide_user_not_found is enabled).
func NewAccountStatusError(message string) *AuthenticationError {
	key := message
	if key == "" {
		key = MessageInvalidCredentials
	}
	return &AuthenticationError{
		kind:       ErrAccountStatus,
		message:    ErrAccountStatus.Error(),
		messageKey: key,
	}
}

// NewAuthenticationError reports any other authentication failure
// (Symfony: AuthenticationException). message and cause are for logs only: the
// public message is always [MessageAuthenticationFailed]. cause may be nil.
func NewAuthenticationError(message string, cause error) *AuthenticationError {
	return &AuthenticationError{message: message, cause: cause}
}

// Error returns the message intended for logs. It must not be shown to end
// users: use [AuthenticationError.MessageKey].
func (e *AuthenticationError) Error() string {
	if e == nil {
		return ErrAuthentication.Error()
	}
	message := e.message
	if message == "" {
		message = ErrAuthentication.Error()
	}
	if e.cause != nil {
		return message + ": " + e.cause.Error()
	}
	return message
}

// MessageKey returns the message that is safe to show to the end user
// (Symfony: AuthenticationException::getMessageKey). An unknown user and a
// wrong password return the same key.
func (e *AuthenticationError) MessageKey() string {
	if e == nil {
		return MessageAuthenticationFailed
	}
	if e.messageKey != "" {
		return e.messageKey
	}
	// A generic error wrapping "user not found" must not become a way to
	// tell unknown users from wrong passwords.
	if errors.Is(e.cause, ErrUserNotFound) || errors.Is(e.cause, ErrBadCredentials) {
		return MessageInvalidCredentials
	}
	return MessageAuthenticationFailed
}

// UserIdentifier returns the identifier that could not be found, when the
// error was built by [NewUserNotFoundError], and "" otherwise. It is
// attacker-controlled input and may contain a mistyped password.
func (e *AuthenticationError) UserIdentifier() string {
	if e == nil {
		return ""
	}
	return e.identifier
}

// Unwrap returns the underlying cause, or nil.
func (e *AuthenticationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is reports whether target is [ErrAuthentication] or the sentinel of this
// error's kind. It is used by [errors.Is].
func (e *AuthenticationError) Is(target error) bool {
	if e == nil {
		return false
	}
	return target == ErrAuthentication || (e.kind != nil && target == e.kind)
}

// AccessDeniedError is returned when an authorization check fails
// (Symfony: AccessDeniedException). The HTTP layer turns it into a 403
// response, or starts authentication when the token is anonymous.
//
// It matches [ErrAccessDenied] with [errors.Is]. The zero value is valid and
// reads [MessageAccessDenied].
type AccessDeniedError struct {
	// Attributes are the attributes that were not granted.
	Attributes []string
	// Subject is the subject of the decision, or nil.
	Subject any

	message string
}

// NewAccessDeniedError returns an access denied error. An empty message
// defaults to [MessageAccessDenied].
func NewAccessDeniedError(message string) *AccessDeniedError {
	return &AccessDeniedError{message: message}
}

// Error returns the message of the error. Attributes and Subject are never
// part of it.
func (e *AccessDeniedError) Error() string {
	if e == nil || e.message == "" {
		return MessageAccessDenied
	}
	return e.message
}

// Is reports whether target is [ErrAccessDenied]. It is used by [errors.Is].
func (e *AccessDeniedError) Is(target error) bool {
	return target == ErrAccessDenied
}

// SafeMessage returns the text that may be shown to an end user for err,
// whatever its origin:
//
//   - nil gives "";
//   - an [*AuthenticationError] (possibly wrapped) gives its MessageKey;
//   - an [*AccessDeniedError] gives [MessageAccessDenied];
//   - a bare [ErrUserNotFound] or [ErrBadCredentials], as a custom
//     [UserProvider] may return, gives [MessageInvalidCredentials];
//   - anything else gives [MessageAuthenticationFailed].
//
// The text of err itself is never returned.
func SafeMessage(err error) string {
	if err == nil {
		return ""
	}
	var authErr *AuthenticationError
	if errors.As(err, &authErr) {
		return authErr.MessageKey()
	}
	if errors.Is(err, ErrAccessDenied) {
		return MessageAccessDenied
	}
	if errors.Is(err, ErrUserNotFound) || errors.Is(err, ErrBadCredentials) {
		return MessageInvalidCredentials
	}
	return MessageAuthenticationFailed
}
