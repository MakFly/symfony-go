// Package messenger is the Go counterpart of the Symfony Messenger component:
// a message bus with middleware, type-safe handlers, routing to transports,
// a worker that consumes them, retries with back-off and a failure transport.
//
// The vocabulary is Symfony's (Envelope, Stamp, MessageBus, Middleware,
// Transport, Worker, RetryStrategy, failure transport), the implementation is
// plain Go on the standard library: context first, errors instead of
// exceptions, generics instead of reflection-driven attributes, no global
// state.
//
// # Wiring
//
//	handlers := messenger.NewHandlerRegistry()
//	messenger.Handle(handlers, func(ctx context.Context, m SendWelcomeEmail) error { ... })
//
//	types := messenger.NewTypeRegistry()
//	_ = messenger.RegisterMessage[SendWelcomeEmail](types, "app.send_welcome_email")
//
//	async, _ := messenger.NewTransportFromDSN("file:///var/spool/app/async",
//		messenger.TransportOptions{Serializer: messenger.NewJSONSerializer(types)})
//
//	routing := messenger.NewRouting()
//	messenger.Route[SendWelcomeEmail](routing, "async")
//
//	bus := messenger.NewBus(
//		messenger.AddBusNameStampMiddleware("messenger.bus.default"),
//		messenger.SendMessageMiddleware(routing, messenger.SenderMap{"async": async}),
//		messenger.HandleMessageMiddleware(handlers),
//	)
//	_, err := bus.Dispatch(ctx, SendWelcomeEmail{UserID: 42})
//
//	// In the consumer process (Symfony: bin/console messenger:consume async):
//	worker := messenger.NewWorker(map[string]messenger.Receiver{"async": async}, bus,
//		messenger.WithFailureTransport(failed))
//	err = worker.Run(ctx)
//
// A message is matched to handlers and routes by its exact dynamic type, so
// dispatching SendWelcomeEmail{} and *SendWelcomeEmail are two different
// messages. Handlers and routes may also be registered for an interface type,
// in which case they apply to every message implementing it.
//
// # Delivery guarantees
//
// Messenger gives at-least-once delivery for messages sent to a durable
// transport, never exactly-once. Handlers must therefore be idempotent. The
// precise contract is:
//
//   - Dispatch. When Dispatch returns a nil error for a routed message, every
//     transport's Send returned successfully. For the file transport this means
//     the message file and its directory entry were fsynced. When a message is
//     routed to several transports and one Send fails, the earlier ones already
//     have the message: the returned *SendFailedError lists them, and a caller
//     that dispatches again creates duplicates there.
//
//   - Handle then acknowledge. The worker dispatches a received message on the
//     bus and acknowledges it only after the bus returned without error. A crash
//     between the two leaves the message claimed but not acknowledged; the
//     transport redelivers it (the file transport after its visibility timeout),
//     so the handlers run again.
//
//   - Several handlers. When a message has several handlers, all of them run
//     and the failures are collected in a *HandlerFailedError. The retried
//     envelope carries one HandledStamp per handler that succeeded and those
//     handlers are skipped on redelivery, as Symfony does. This relies on stable
//     handler names: named functions and methods have one, anonymous functions
//     need HandlerName, otherwise they simply run again after a retry through a
//     durable transport.
//
//   - Retry. A failed message is sent again (retry sender, DelayStamp,
//     incremented RedeliveryStamp) before the original is rejected, so a crash in
//     between duplicates the message rather than losing it. Retries are bounded:
//     the retry strategy decides (three retries by default), an
//     UnrecoverableError is never retried, and a RecoverableError is retried past
//     the strategy's limit but only up to a hard ceiling
//     (WithRecoverableRetryLimit). There is no infinite retry.
//
//   - Failure transport. A message that will not be retried is sent to the
//     failure transport with an ErrorDetailsStamp and only then rejected. When
//     the retry copy or the failure copy cannot be stored, the original is left
//     unacknowledged instead of being rejected: nothing is deleted before a copy
//     is safe. Without a failure transport, such a message is logged at error
//     level and dropped, as in Symfony.
//
//   - Poison messages. A handler that panics is recovered and treated as a
//     failure. A message that takes its worker process down is redelivered after
//     the visibility timeout with a StaleRedeliveryStamp; past
//     WithMaxStaleRedeliveries (three by default) it is failed without being
//     handled again.
//
//   - Slow handlers. While a message is being handled, the worker tells a
//     receiver implementing Keepaliver (the file and Doctrine transports) that
//     it is still in progress, every 30 seconds by default (WithKeepalive), so
//     that it is not redelivered to a second worker when the handler outlasts
//     the redelivery timeout. That timeout must be longer than the interval.
//
//   - Corrupted payloads. A payload that cannot be decoded (malformed body,
//     unknown message type) is surfaced by the receiver as an UndecodableMessage.
//     The worker never dispatches it: it stores the raw payload in the failure
//     transport when that transport implements RawSender (the file and in-memory
//     transports do), with the name of the transport it came from when it
//     implements RawMessageSender, otherwise logs and drops it, then rejects it.
//     It is never retried in a loop: a failure transport consumed with itself
//     as failure transport parks such a message again at most once per idle
//     pause of the worker, and never loses it.
//
//   - Shutdown. Cancelling the context given to Worker.Run (or calling
//     Worker.Stop) lets the message being handled finish: handlers receive a
//     context that is not cancelled by the shutdown, and the message is
//     acknowledged or rejected before Run returns. Run does not start another
//     message. A handler that never returns blocks the shutdown; bound it with
//     WithHandlerTimeout.
//
// What is not guaranteed: exactly-once processing, ordering once retries or
// several workers are involved, and any durability for the in-memory and sync
// transports. See FileTransport for the limits of the spool directory.
package messenger
