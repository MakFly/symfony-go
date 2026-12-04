package messenger

import "time"

// DelayStamp asks the transport not to deliver the message before Delay has
// elapsed. It survives serialization.
//
// Symfony: DelayStamp.
type DelayStamp struct {
	Delay time.Duration `json:"delay_ns"`
}

// HandledStamp records that the handler named HandlerName handled the message
// and what it returned. The handler name survives serialization so that a
// redelivered message skips the handlers that already succeeded; Result does
// not leave the process.
//
// The stamp of a handler without a stable name (an anonymous function
// registered without HandlerName) is not serialized at all: see HandlerName.
//
// Symfony: HandledStamp.
type HandledStamp struct {
	Result      any    `json:"-"`
	HandlerName string `json:"handler_name"`

	// volatile is set when HandlerName is only meaningful in this process.
	volatile bool
}

// ReceivedStamp marks an envelope received from a transport. The send
// middleware does not route such an envelope again. It is never serialized.
//
// Symfony: ReceivedStamp.
type ReceivedStamp struct {
	TransportName string
}

// ConsumedByWorkerStamp marks an envelope dispatched by a Worker, as opposed
// to one handled synchronously through the sync transport.
//
// Symfony: ConsumedByWorkerStamp.
type ConsumedByWorkerStamp struct{}

// SentStamp marks an envelope sent to the transport named SenderName.
//
// Symfony: SentStamp.
type SentStamp struct {
	SenderName string
}

// TransportMessageIDStamp carries the identifier a transport gave the
// message. Transports replace it on Send and on Get.
//
// Symfony: TransportMessageIdStamp.
type TransportMessageIDStamp struct {
	ID string `json:"id"`
}

// RedeliveryStamp counts the retries of a message. An envelope carries at
// most one: the worker replaces it on every retry.
//
// Symfony: RedeliveryStamp.
type RedeliveryStamp struct {
	RetryCount    int       `json:"retry_count"`
	RedeliveredAt time.Time `json:"redelivered_at"`
}

// BusNameStamp names the bus a message was dispatched on, so that a worker
// can dispatch it on the same bus (see RoutableBus).
//
// Symfony: BusNameStamp.
type BusNameStamp struct {
	BusName string `json:"bus_name"`
}

// ErrorDetailsStamp describes the last failure of a message. The worker adds
// it to retried messages and to messages sent to the failure transport, and
// keeps only the most recent one.
//
// Symfony: ErrorDetailsStamp.
type ErrorDetailsStamp struct {
	// Message is the error text, truncated when very long.
	Message string `json:"message"`
	// ErrorType is the Go type of the error (the first handler error for a
	// HandlerFailedError), the counterpart of Symfony's exception class.
	ErrorType string `json:"error_type,omitempty"`
	// Stack is the stack trace when the failure was a recovered panic.
	Stack string `json:"stack,omitempty"`
	// OccurredAt is when the worker observed the failure.
	OccurredAt time.Time `json:"occurred_at"`
}

// TransportNamesStamp forces the transports a message is sent to, overriding
// the Routing. An empty list handles the message synchronously.
//
// Symfony: TransportNamesStamp.
type TransportNamesStamp struct {
	Names []string
}

// SentToFailureTransportStamp marks a message parked in the failure transport
// and remembers which transport it was consumed from.
//
// Symfony: SentToFailureTransportStamp.
type SentToFailureTransportStamp struct {
	OriginalReceiverName string `json:"original_receiver_name"`
}

// StaleRedeliveryStamp is added by a receiver to a message it delivers again
// because an earlier delivery was neither acknowledged nor rejected in time,
// typically because the worker handling it died. Count is the number of such
// redeliveries. The worker fails the message without handling it once Count
// exceeds WithMaxStaleRedeliveries.
type StaleRedeliveryStamp struct {
	Count int
}

// RetryCount returns the number of times the message was retried, taken from
// its RedeliveryStamp.
//
// Symfony: RedeliveryStamp::getRetryCountFromEnvelope.
func RetryCount(env Envelope) int {
	s, _ := Last[RedeliveryStamp](env)
	return s.RetryCount
}
