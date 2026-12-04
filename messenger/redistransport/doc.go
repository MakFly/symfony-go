// Package redistransport is a Messenger transport on a Redis stream, the
// way Symfony's Redis transport (symfony/redis-messenger) uses it — same
// keys, same entries, same consumer group, same handling of delayed
// messages. A Symfony PHP application and a Symfony Go application pointed
// at the same stream send messages to each other, and their workers can
// share a consumer group:
//
//	┌──────────────┐   XADD   ┌──────────────────────┐   XREADGROUP   ┌──────────────┐
//	│ Symfony PHP  │ ───────► │  stream "orders"     │ ─────────────► │  Symfony Go  │
//	│ dispatch()   │          │  group  "symfony"    │ ─────────────► │  PHP worker  │
//	└──────────────┘          └──────────────────────┘  one consumer  └──────────────┘
//	                                    ▲                 per message
//	        delayed: ZADD               │ moved when due (by any worker)
//	        "orders__queue" ────────────┘
//
// It speaks RESP itself, on the standard library: no dependency.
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
//	            orders:
//	                dsn: 'redis://redis:6379/orders'
//	                serializer: messenger.transport.symfony_serializer
//	                options:
//	                    consumer: '%env(MESSENGER_CONSUMER_NAME)%'
//
// Each PHP worker sharing a group with others needs its own consumer name;
// Symfony's default, "consumer", is the same for all.
//
// # On the Go side
//
//	type OrderPaid struct {
//		OrderID int    `json:"orderId"`
//		Email   string `json:"email"`
//	}
//
//	serializer := symfonyserializer.NewSerializer()
//	symfonyserializer.Map[OrderPaid](serializer, `App\Message\OrderPaid`)
//	transport, err := redistransport.New("redis://redis:6379/orders", serializer)
//
// or, with the MessengerBundle, cfg.Transport("orders", "redis://redis:6379/orders")
// and messengerbundle.PHPClass.
//
// # The DSN
//
//	redis[s]://[[user]:password@]host[:port][/stream[/group[/consumer]]][?options]
//	redis:///path/to/redis.sock?stream=…
//
// as Symfony reads it: "redis://secret@host" is a password, the path names
// the stream (not the database: that is dbindex), the user and password are
// URL-decoded, the path is not. valkey:// and valkeys:// are accepted too.
// Options, with Symfony's names and defaults:
//
//	stream               messages
//	group                symfony
//	consumer             (Symfony: "consumer"; here a name unique to each transport instance)
//	auto_setup           true    create the stream and the group on first use
//	delete_after_ack     true    XDEL the entry once acknowledged
//	delete_after_reject  true    XDEL the entry once rejected
//	stream_max_entries   0       XADD MAXLEN ~ n when > 0
//	redeliver_timeout    3600    seconds before another consumer may claim an unacknowledged message
//	claim_interval       60000   milliseconds between two looks for such messages
//	dbindex              0       SELECT
//	auth                         password, overrides the one of the DSN
//	serializer           1       phpredis serializer: 1 (PHP, Symfony's default) or 0 (none)
//	timeout              0       connect timeout in seconds; 0 is 5 s here (unlimited in PHP)
//	read_timeout         0       read/write timeout in seconds; 0 is 10 s here
//	lazy                 false   accepted; the connection is always opened at the first command
//	ssl[verify_peer], ssl[verify_peer_name], ssl[cafile], ssl[peer_name]   for rediss://
//
// Refused with an error rather than ignored: Redis Sentinel (sentinel,
// redis_sentinel, sentinel_master), Redis Cluster (several hosts,
// cluster=true, host[…]), persistent_id, retry_interval other than 0, the
// other ssl[…] options, serializer values other than 0 and 1, and any
// unknown option.
//
// # What is stored
//
// An entry has one field, "message": the JSON {"body": …, "headers": {…}}
// of the Symfony serializer, wrapped by the phpredis serializer as a PHP
// serialized string, s:<bytes>:"<json>"; — what Symfony with phpredis
// stores. A delayed message is a member of the sorted set "<stream>__queue":
// the JSON {"body", "headers", "uniqid"}, scored with its due date in
// milliseconds since the epoch; Get, of any worker, moves the due ones to
// the stream with Symfony's own Lua script. A message is due when the clock
// of the worker says so: the machines must have synchronized clocks.
//
// # Guarantees
//
// Delivery is at least once. Each entry of the stream is delivered to one
// consumer of the group. A worker that dies keeps its messages until
// redeliver_timeout has passed; then another worker claims them (XCLAIM
// with that minimum idle time, so that only one does) and they carry a
// messenger.StaleRedeliveryStamp counting the redeliveries. A handler must
// finish within redeliver_timeout, or call Keepalive, and must tolerate
// being run twice. Ack and Reject only remove a message this consumer still
// owns: the late answer of a worker whose message was claimed by another
// one is reported as messenger.ErrMessageNotFound.
//
// A message that cannot be decoded is returned as a
// messenger.UndecodableMessage; parked in a failure stream with
// SendRawMessage, it keeps its body, its headers and the transport it came
// from (Symfony's SentToFailureTransportStamp header, which a PHP worker
// loads), so that the application knowing its class can replay it.
//
// Get never blocks. While Redis cannot be reached it reports no message,
// for at most OutageTolerance (one minute by default), then returns the
// error, which stops the worker. A broken connection is reopened at the
// next command; a command whose reply was lost with the connection fails —
// Send then returns an error although the message may have been stored.
//
// Redis 6.2 or later is required (XPENDING … IDLE, XRANGE with exclusive
// bounds). Only Redis 7 is tested.
package redistransport
