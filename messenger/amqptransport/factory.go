package amqptransport

import (
	"errors"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messengerbundle"
)

// Factory creates the transport of an amqp:// or amqps:// DSN for the
// MessengerBundle, with the serializer holding the PHP classes declared with
// messengerbundle.PHPClass. Register it for both schemes:
//
//	cfg.TransportFactory("amqp", amqptransport.Factory)
//	cfg.TransportFactory("amqps", amqptransport.Factory)
//	cfg.Transport("orders", "amqp://guest:guest@localhost:5672/%2f/orders")
//
// It does not connect: the application boots, and its console commands run,
// while RabbitMQ is down.
func Factory(dsn string, fc messengerbundle.FactoryContext) (messenger.Transport, error) {
	if fc.Symfony == nil {
		return nil, errors.New("amqptransport: the factory context has no Symfony serializer")
	}
	return New(dsn, fc.Symfony)
}

var _ messengerbundle.TransportFactory = Factory
