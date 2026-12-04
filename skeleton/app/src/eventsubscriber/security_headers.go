// Package eventsubscriber holds the event subscribers of the application.
// Symfony: src/EventSubscriber/.
package eventsubscriber

import (
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpkernel"
)

// SecurityHeadersSubscriber adds defensive headers to every response.
type SecurityHeadersSubscriber struct{}

// NewSecurityHeadersSubscriber is registered in config/services.go.
func NewSecurityHeadersSubscriber() *SecurityHeadersSubscriber {
	return &SecurityHeadersSubscriber{}
}

// Subscribe registers the listeners of the subscriber.
// Symfony: getSubscribedEvents().
func (s *SecurityHeadersSubscriber) Subscribe(d *event.Dispatcher) {
	event.Listen(d, s.onResponse)
}

func (s *SecurityHeadersSubscriber) onResponse(e *httpkernel.ResponseEvent) error {
	if !e.IsMainRequest() {
		return nil
	}
	for name, value := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	} {
		if e.Response.Header.Get(name) == "" {
			e.Response.Header.Set(name, value)
		}
	}
	return nil
}
