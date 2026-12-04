package framework

import (
	"context"

	"github.com/MakFly/symfony-go/httpfoundation"
)

// This file holds the contracts through which the framework uses features
// that other bundles provide. The framework never imports those bundles: it
// asks the container for the interface, and explains which bundle to enable
// when nothing implements it. Symfony does the same with the optional
// services of AbstractController.

// Templates renders the templates of the application.
// Implemented by the TemplatingBundle.
type Templates interface {
	// Exists reports whether a template exists.
	Exists(view string) bool
	// RenderView renders a template for a request.
	RenderView(r *httpfoundation.Request, view string, vars map[string]any) (string, error)
}

// User is the authenticated user, as seen by the framework. It has the
// method set of security.User, so values convert both ways.
type User interface {
	UserIdentifier() string
	Roles() []string
}

// Security gives access to the authenticated user and to authorization.
// Implemented by the SecurityBundle. Symfony: the Security helper service.
type Security interface {
	// User returns the authenticated user of the request the context
	// belongs to, or nil.
	User(ctx context.Context) User
	// IsGranted reports whether that user is granted the attribute.
	IsGranted(ctx context.Context, attribute string, subject any) bool
	// DenyAccessUnlessGranted returns an access denied error unless the
	// user is granted the attribute.
	DenyAccessUnlessGranted(ctx context.Context, attribute string, subject any) error
}

// PayloadValidator validates the payloads decoded by MapRequestPayload.
// Implemented by the ValidatorBundle.
type PayloadValidator interface {
	// ValidatePayload returns nil for a valid payload, and otherwise an
	// error carrying the HTTP status to answer with (422).
	ValidatePayload(ctx context.Context, payload any) error
}

// ProblemDetailer is implemented by errors that add members to the
// application/problem+json document sent for them — for instance the list
// of violations of an invalid payload. The members describe the request of
// the client, so they are sent in every environment: never put internal
// details in them.
type ProblemDetailer interface {
	ProblemDetails() map[string]any
}

// Requirer is implemented by bundles that need other bundles to be
// registered before them in config/bundles.go. The kernel refuses to boot
// otherwise, with a message naming the missing bundle.
type Requirer interface {
	Requires() []string
}
