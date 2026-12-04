package doctrinetransport

import "github.com/MakFly/symfony-go/messenger/symfonyserializer"

// Serializer is the Symfony-compatible serializer, shared by every transport
// that exchanges messages with a Symfony PHP application.
type Serializer = symfonyserializer.Serializer

// ForeignStamps holds the stamps of a received message that Go does not
// understand, written back unchanged when the message is sent again.
type ForeignStamps = symfonyserializer.ForeignStamps

// NewSerializer returns a serializer knowing no message type yet: see [Map].
func NewSerializer() *Serializer { return symfonyserializer.NewSerializer() }

// Map declares that the Go type M travels as the PHP class phpClass.
// See [symfonyserializer.Map].
func Map[M any](s *Serializer, phpClass string) error { return symfonyserializer.Map[M](s, phpClass) }
