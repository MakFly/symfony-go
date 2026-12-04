// Package amqptransport is a Messenger transport on RabbitMQ (AMQP 0-9-1),
// wire-compatible with Symfony's AMQP transport (symfony/amqp-messenger): a
// Symfony PHP application and a Symfony Go application pointed at the same
// broker send messages to each other, delayed messages and retries included.
//
//	┌──────────────┐  publish   ┌──────────────────────────────┐   basic.get   ┌──────────────┐
//	│ Symfony PHP  │ ─────────► │ exchange "orders" (fanout)   │ ────────────► │  Symfony Go  │
//	│ dispatch()   │            │   └─► queue "orders"         │ ◄──── ack ─── │  worker      │
//	└──────────────┘            └──────────────────────────────┘               └──────────────┘
//
// It lives in its own Go module, because it needs a client library
// (github.com/rabbitmq/amqp091-go), while the framework uses the standard
// library only.
//
// # On the Symfony side
//
// The transport must use the Symfony serializer; the default one writes
// PHP's own serialization format, which only PHP reads:
//
//	# config/packages/messenger.yaml
//	framework:
//	    messenger:
//	        transports:
//	            orders:
//	                dsn: 'amqp://guest:guest@rabbitmq:5672/%2f/orders'
//	                serializer: messenger.transport.symfony_serializer
//
// # On the Go side
//
// With the MessengerBundle, register the factory and declare the transport
// with the same DSN; each message type is mapped to the PHP class it travels
// as, and its JSON field names are the PHP property names:
//
//	messengerbundle.New(func(cfg *messengerbundle.Config) {
//		cfg.TransportFactory("amqp", amqptransport.Factory)
//		cfg.Transport("orders", "amqp://guest:guest@rabbitmq:5672/%2f/orders")
//		messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
//	})
//
// Without the bundle: amqptransport.New(dsn, serializer), with a
// symfonyserializer.Serializer.
//
// # The DSN
//
// It is Symfony's: amqp[s]://user:password@host:port/vhost/exchange, the
// vhost percent-encoded ("%2f" is "/"), the exchange "messages" by default,
// and options in the query string, nested the PHP way:
//
//	exchange[name], exchange[type] (fanout; direct when the name is empty),
//	exchange[default_publish_routing_key], exchange[arguments][…]
//	queues[<name>][binding_keys][], queues[<name>][binding_arguments][…],
//	queues[<name>][arguments][…]   (one queue named after the exchange of
//	                                the path when there is none)
//	delay[exchange_name] (delays), delay[queue_name_pattern]
//	(delay_%exchange_name%_%routing_key%_%delay%), delay[arguments][…],
//	delay[daily_delay_queues]
//	auto_setup (true), heartbeat, connect_timeout, confirm_timeout,
//	connection_name, frame_max, channel_max, host, port, vhost, user, login,
//	password; with amqps://: cacert, cert, key, verify
//
// Arguments are strings, as PHP reads them from a DSN, except the queue
// arguments Symfony converts to integers (x-message-ttl, x-expires,
// x-max-length, x-max-length-bytes, x-max-priority, x-delay,
// x-delivery-limit): a queue is declared with exactly the arguments, types
// included, the PHP side declares it with, or RabbitMQ refuses the second
// declaration. An option this package does not know is an error; the
// Symfony options it does not support — exchange[flags],
// exchange[bindings], queues[…][flags], persistent, read_timeout,
// write_timeout, rpc_timeout, sasl_method, retry — are errors too. The
// options Symfony also takes from messenger.yaml must be in the DSN here.
//
// # What travels
//
// The body is the message as JSON; the headers of the serializer are the
// AMQP headers, except Content-Type, which is the content_type property.
// Messages are persistent (delivery_mode 2) and carry a timestamp, as
// Symfony's do, and a message_id, which Symfony does not set but reads as
// the TransportMessageIdStamp.
//
// # Delays and retries
//
// A message with a DelayStamp goes, like in Symfony, through the direct
// exchange "delays" to a queue named after the delay —
// delay_orders__5000_delay — whose messages expire after the delay
// (x-message-ttl) and are dead-lettered back to the exchange of the
// transport, with their routing key. A retry goes to
// delay_orders_orders_1000_retry and from there, through the default
// exchange, to the queue it came from only. The delay queues delete
// themselves 10 seconds after their last message left. Delays are whole
// milliseconds, rounded up, and capped to about 48 days: RabbitMQ refuses a
// longer TTL.
//
// # Guarantees
//
// Send returns once the broker confirmed the message (publisher confirms)
// and routed it to a queue: an unroutable message (mandatory flag) is an
// error. Delivery is at least once: a message received and not
// acknowledged is delivered again when the connection of its worker is
// lost; it then carries a messenger.StaleRedeliveryStamp. Handlers must
// tolerate being run twice.
//
// A lost connection is reopened at the next call. Get absorbs a broker lost
// in the middle of a run for ReconnectGrace, reporting no message, then
// fails; before the transport ever connected it fails at once, so that a
// worker started against an unreachable broker does not stop as if its
// queues were empty (--stop-when-empty). An Ack or a
// Reject after the connection was lost is an error wrapping
// messenger.ErrMessageNotFound: the broker delivers the message again.
//
// A message that cannot be decoded is returned as a
// messenger.UndecodableMessage whose payload is its body and string headers;
// SendRawMessage parks it with them, the decoding error and the transport it
// came from (Symfony's SentToFailureTransportStamp header), and the same
// message comes back with the same payload, as the worker requires.
//
// The transport does not implement messenger.Keepaliver: a message
// received from RabbitMQ stays reserved as long as the connection lives,
// and AMQP has no way to extend the delivery acknowledgement timeout
// (consumer_timeout, 30 minutes by default) that the broker may enforce.
package amqptransport
