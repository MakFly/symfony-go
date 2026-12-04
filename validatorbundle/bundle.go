// Package validatorbundle integrates the validator component into the
// framework: it registers the validator service and validates the payloads
// decoded by AbstractController.MapRequestPayload, answering an invalid one
// with a 422 that lists the violations.
// Symfony: the framework.validation configuration.
package validatorbundle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/validator"
)

// BundleName is the name of the bundle, for framework.Requirer.
const BundleName = "ValidatorBundle"

// Config is the configuration of the bundle.
type Config struct {
	// Options configure the validator (translator, property names).
	Options []validator.Option
}

// Bundle is the ValidatorBundle.
type Bundle struct {
	configure []func(*Config)
}

// New creates the bundle. Register it after the FrameworkBundle.
func New(configure ...func(*Config)) *Bundle {
	return &Bundle{configure: configure}
}

// Name implements framework.Bundle.
func (*Bundle) Name() string { return BundleName }

// Requires implements framework.Requirer.
func (*Bundle) Requires() []string { return []string{framework.BundleName} }

// Build implements framework.Bundle.
func (vb *Bundle) Build(b *di.Builder, _ *framework.Kernel) error {
	cfg := Config{}
	for _, configure := range vb.configure {
		configure(&cfg)
	}
	b.Set(validator.New(cfg.Options...))
	b.Register(func(v *validator.Validator) *payloadValidator {
		return &payloadValidator{validator: v}
	}, di.As[framework.PayloadValidator]())
	return nil
}

type payloadValidator struct {
	validator *validator.Validator
}

// ValidatePayload implements framework.PayloadValidator.
func (p *payloadValidator) ValidatePayload(ctx context.Context, payload any) error {
	violations, err := p.validator.Validate(ctx, payload)
	if errors.Is(err, validator.ErrMaxDepth) {
		// A decoded body cannot contain itself: the client nested it that
		// deep.
		return httpkernel.BadRequest("The request payload is nested too deeply.", err)
	}
	if err != nil {
		return fmt.Errorf("cannot validate the request payload: %w", err)
	}
	if violations.Has() {
		return &ViolationsError{Violations: violations}
	}
	return nil
}

// ViolationsError is the error of an invalid request payload. It maps to a
// 422 and adds the violations to the application/problem+json document, in
// the shape Symfony gives them.
// Symfony: UnprocessableEntityHttpException wrapping ValidationFailedException.
type ViolationsError struct {
	Violations validator.ViolationList
}

func (e *ViolationsError) Error() string {
	return "Validation failed: " + e.detail(func(v validator.Violation) string { return v.Message })
}

// Unwrap exposes the *validator.ValidationFailedError.
func (e *ViolationsError) Unwrap() error { return e.Violations.AsError() }

// StatusCode implements httpkernel.StatusCoder.
func (e *ViolationsError) StatusCode() int { return http.StatusUnprocessableEntity }

func (e *ViolationsError) detail(message func(validator.Violation) string) string {
	lines := make([]string, 0, len(e.Violations))
	for _, v := range e.Violations {
		if v.PropertyPath != "" {
			lines = append(lines, v.PropertyPath+": "+message(v))
		} else {
			lines = append(lines, message(v))
		}
	}
	return strings.Join(lines, "\n")
}

// redacted lists the parameters left out of the response, and what stands
// for them in the messages: the invalid value ("{{ value }}"), and the value
// it is compared with ("{{ compared_value }}"), which may be read from
// another field of the request, such as the password a confirmation must
// equal, or from server-side data.
var redacted = map[string]string{
	"{{ value }}":          "***",
	"{{ compared_value }}": "***",
}

// publicMessage renders the message of v with the redacted parameters
// replaced.
func publicMessage(v validator.Violation) string {
	overrides := map[string]string{}
	for name, replacement := range redacted {
		if _, ok := v.Parameters[name]; ok {
			overrides[name] = replacement
		}
	}
	if len(overrides) == 0 {
		return v.Message
	}
	return v.MessageWith(overrides)
}

// ProblemDetails implements framework.ProblemDetailer. Unlike Symfony, the
// values are left out of the document: neither the invalid value ("{{ value
// }}") nor the value it is compared with ("{{ compared_value }}") appear in
// the parameters, and the messages are rendered with "***" in their place.
// An error response is easily logged, and either may be a password. Error
// and the Violations keep the full messages for the server's logs.
func (e *ViolationsError) ProblemDetails() map[string]any {
	violations := make([]map[string]any, 0, len(e.Violations))
	for _, v := range e.Violations {
		parameters := map[string]string{}
		for name, value := range v.Parameters {
			if _, hidden := redacted[name]; !hidden {
				parameters[name] = value
			}
		}
		item := map[string]any{
			"propertyPath": v.PropertyPath,
			"title":        publicMessage(v),
			"template":     v.MessageTemplate,
			"parameters":   parameters,
		}
		if v.Code != "" {
			item["type"] = "urn:uuid:" + v.Code
		}
		violations = append(violations, item)
	}
	return map[string]any{
		"type":       "https://symfony.com/errors/validation",
		"title":      "Validation Failed",
		"detail":     e.detail(publicMessage),
		"violations": violations,
	}
}
