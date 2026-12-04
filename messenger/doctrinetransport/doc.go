// Package doctrinetransport is a Messenger transport that stores messages
// in a database table, the way Symfony's Doctrine transport does — in the
// same table, with the same queries and the same message format. A Symfony
// PHP application and a Symfony Go application sharing a database can
// therefore send messages to each other:
//
//	┌──────────────┐   INSERT    ┌─────────────────────┐   claim + DELETE   ┌──────────────┐
//	│ Symfony PHP  │ ──────────► │  messenger_messages │ ◄───────────────── │  Symfony Go  │
//	│ dispatch()   │             │  queue_name = "go"  │                    │  worker      │
//	└──────────────┘             └─────────────────────┘                    └──────────────┘
//
// and the other way round, on another queue_name.
//
// # On the Symfony side
//
// The transport must use the JSON serializer; the default one writes PHP's
// own serialization format, which only PHP reads:
//
//	# config/packages/messenger.yaml
//	framework:
//	    messenger:
//	        transports:
//	            go:
//	                dsn: 'doctrine://default?queue_name=go'
//	                serializer: messenger.transport.symfony_serializer
//
// # On the Go side
//
// Each message type is mapped to the PHP class it travels as, and its JSON
// field names must be the PHP property names:
//
//	type OrderPaid struct {
//		OrderID int    `json:"orderId"`
//		Email   string `json:"email"`
//	}
//
//	serializer := doctrinetransport.NewSerializer()
//	doctrinetransport.Map[OrderPaid](serializer, `App\Message\OrderPaid`)
//	transport, err := doctrinetransport.New(db, serializer, doctrinetransport.Queue("go"))
//
// # Guarantees
//
// Delivery is at least once. A message is claimed by setting its
// delivered_at column, in one statement that skips the rows other workers
// are claiming, and deleted when acknowledged. A worker that dies keeps its
// claim until RedeliverTimeout (one hour by default) has passed, then the
// message is delivered again: a handler must tolerate being run twice. A
// handler that runs longer than that time keeps its message as long as the
// worker refreshes the claim with Keepalive (messenger.WithKeepalive, on by
// default, whose interval must stay well below RedeliverTimeout); without
// it, the handler must finish within that time.
//
// A message the worker cannot decode is parked in the failure queue with its
// original body and headers, plus Symfony's SentToFailureTransportStamp
// naming the queue it came from, which a PHP worker reads too.
//
// Send joins the database transaction of its context, when there is one:
// a message dispatched inside db.Transaction is stored if and only if the
// transaction commits, with the business data it announces.
//
// PostgreSQL, MySQL (8.0 and later), MariaDB (10.6 and later) and SQLite
// are supported: the server must know FOR UPDATE SKIP LOCKED.
//
// On MySQL and MariaDB a schema change commits the transaction in progress:
// the table is never created inside a transaction there. A process whose
// first use of the transport is a Send inside db.Transaction must call
// Setup at start-up.
package doctrinetransport
