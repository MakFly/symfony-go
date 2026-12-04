package messenger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Defaults of the worker.
const (
	// DefaultWorkerSleep is how long the worker waits when every receiver is
	// empty before polling again.
	DefaultWorkerSleep = time.Second
	// DefaultMaxStaleRedeliveries is how many times a message may come back
	// after an expired claim before it is failed without being handled.
	DefaultMaxStaleRedeliveries = 3
	// DefaultRecoverableRetryLimit caps the retries of a message failing with
	// a RecoverableError.
	DefaultRecoverableRetryLimit = 100
)

// ErrWorkerRunning is returned by Worker.Run when the worker already runs.
var ErrWorkerRunning = errors.New("messenger: the worker is already running")

// TooManyRedeliveriesError is the failure of a message that came back too
// many times after an expired claim: it probably kills the worker handling
// it. The message is not handled again and goes to the failure transport.
type TooManyRedeliveriesError struct {
	// Count is the number of redeliveries reported by the transport.
	Count int
	// Max is the limit set with WithMaxStaleRedeliveries.
	Max int
}

// Error implements error.
func (e *TooManyRedeliveriesError) Error() string {
	return fmt.Sprintf("messenger: message was redelivered %d times after an expired claim (limit %d): it was never acknowledged, the worker handling it probably crashed or timed out", e.Count, e.Max)
}

// Worker consumes messages from receivers and dispatches them on a bus.
// See the package documentation for its delivery guarantees.
//
// Symfony: Worker, as run by the messenger:consume command.
type Worker struct {
	receivers map[string]Receiver
	order     []string
	unknown   []string
	bus       Bus

	strategies       map[string]RetryStrategy
	defaultStrategy  RetryStrategy
	retrySenders     map[string]Sender
	failureSender    Sender
	limit            int
	failureLimit     int
	timeLimit        time.Duration
	sleep            time.Duration
	handlerTimeout   time.Duration
	stopWhenEmpty    bool
	maxStale         int
	recoverableLimit int
	logger           *slog.Logger
	clock            Clock

	onReceived []func(ctx context.Context, env Envelope)
	onHandled  []func(ctx context.Context, env Envelope)
	onFailed   []func(ctx context.Context, env Envelope, err error, willRetry bool)
	onRetried  []func(ctx context.Context, env Envelope)
	onStarted  []func(ctx context.Context)
	onStopped  []func(ctx context.Context)

	running atomic.Bool
	mu      sync.Mutex
	stop    context.CancelFunc
}

// WorkerOption configures a Worker.
type WorkerOption func(*Worker)

// WithReceiverOrder sets the order in which the receivers are polled, highest
// priority first: a receiver is polled only when those before it are empty.
// Receivers that are not named come last, in alphabetical order. Without this
// option the receivers are polled in alphabetical order of their names. A
// name that matches no receiver makes Run fail.
//
// Symfony: the order of the receiver names on the messenger:consume command
// line.
func WithReceiverOrder(names ...string) WorkerOption {
	return func(w *Worker) { w.order = slices.Clone(names) }
}

// WithRetryStrategy sets the retry strategy of the messages received from the
// named transport. A nil strategy disables retries for that transport.
func WithRetryStrategy(transport string, strategy RetryStrategy) WorkerOption {
	return func(w *Worker) { w.strategies[transport] = orNoRetry(strategy) }
}

// WithDefaultRetryStrategy sets the retry strategy of the transports that
// have none of their own. The default is DefaultRetryStrategy; a nil strategy
// disables retries.
func WithDefaultRetryStrategy(strategy RetryStrategy) WorkerOption {
	return func(w *Worker) { w.defaultStrategy = orNoRetry(strategy) }
}

func orNoRetry(strategy RetryStrategy) RetryStrategy {
	if strategy == nil {
		return NewMultiplierRetryStrategy(0, DefaultRetryDelay, DefaultRetryMultiplier, 0, DefaultRetryJitter)
	}
	return strategy
}

// WithRetrySender sets the sender retried messages of the named transport are
// sent to. It defaults to the receiver itself when it is also a Sender. A
// transport with no retry sender does not retry: its failed messages go to
// the failure transport.
func WithRetrySender(transport string, sender Sender) WorkerOption {
	return func(w *Worker) {
		if sender != nil {
			w.retrySenders[transport] = sender
		}
	}
}

// WithFailureTransport sets the sender that receives the messages that will
// not be retried, with an ErrorDetailsStamp and a SentToFailureTransportStamp.
// When it implements RawSender it also receives the raw payload of messages
// that could not be decoded.
//
// A worker consuming the failure transport itself, with that same transport
// as its failure transport, puts a message that fails again back at the end
// of it, so the message is never lost. Give such a worker a limit (WithLimit
// with the transport's MessageCount): left running, it would try a poison
// message again on every pass.
//
// Symfony: framework.messenger.failure_transport.
func WithFailureTransport(sender Sender) WorkerOption {
	return func(w *Worker) { w.failureSender = sender }
}

// WithLimit stops the worker after n messages were received, whether they
// were handled or failed. Zero or less means no limit.
//
// Symfony: messenger:consume --limit.
func WithLimit(n int) WorkerOption {
	return func(w *Worker) { w.limit = n }
}

// WithFailureLimit stops the worker after n messages failed. Zero or less
// means no limit.
//
// Symfony: messenger:consume --failure-limit.
func WithFailureLimit(n int) WorkerOption {
	return func(w *Worker) { w.failureLimit = n }
}

// WithTimeLimit stops the worker once it has run for d. The limit is checked
// between messages: a message being handled is never interrupted. Zero or
// less means no limit.
//
// Symfony: messenger:consume --time-limit.
func WithTimeLimit(d time.Duration) WorkerOption {
	return func(w *Worker) { w.timeLimit = d }
}

// WithSleep sets how long the worker waits before polling again when every
// receiver is empty. The default is DefaultWorkerSleep; zero or less polls
// without pause.
//
// Symfony: messenger:consume --sleep.
func WithSleep(d time.Duration) WorkerOption {
	return func(w *Worker) { w.sleep = max(d, 0) }
}

// WithStopWhenEmpty stops the worker as soon as every receiver is empty,
// instead of waiting for new messages. Delayed messages that are not due yet
// do not keep it running.
func WithStopWhenEmpty() WorkerOption {
	return func(w *Worker) { w.stopWhenEmpty = true }
}

// WithHandlerTimeout cancels the context given to the handlers of a message
// after d. A handler that does not return once its context is cancelled still
// blocks the worker. Zero or less means no timeout, the default.
func WithHandlerTimeout(d time.Duration) WorkerOption {
	return func(w *Worker) { w.handlerTimeout = d }
}

// WithMaxStaleRedeliveries sets how many times a message may be redelivered
// after an expired claim (see StaleRedeliveryStamp) before it is failed with
// a *TooManyRedeliveriesError instead of being handled. The default is
// DefaultMaxStaleRedeliveries; a negative value removes the limit.
func WithMaxStaleRedeliveries(n int) WorkerOption {
	return func(w *Worker) { w.maxStale = n }
}

// WithRecoverableRetryLimit caps the number of retries of a message failing
// with a RecoverableError, which is retried past the retry strategy's own
// limit. The default is DefaultRecoverableRetryLimit; zero or less makes a
// RecoverableError obey the strategy like any other error.
func WithRecoverableRetryLimit(n int) WorkerOption {
	return func(w *Worker) { w.recoverableLimit = n }
}

// WithLogger sets the logger. The default is slog.Default().
func WithLogger(logger *slog.Logger) WorkerOption {
	return func(w *Worker) {
		if logger != nil {
			w.logger = logger
		}
	}
}

// WithClock sets the clock used for the idle sleep, the time limit and the
// timestamps of stamps. The default is SystemClock.
func WithClock(clock Clock) WorkerOption {
	return func(w *Worker) {
		if clock != nil {
			w.clock = clock
		}
	}
}

// OnMessageReceived registers a hook called for every received envelope,
// before it is dispatched. The envelope carries its ReceivedStamp; its
// message is an UndecodableMessage when the payload could not be decoded.
// Hooks run on the worker's goroutine; a hook that panics is recovered and
// logged.
//
// Symfony: WorkerMessageReceivedEvent.
func OnMessageReceived(hook func(ctx context.Context, env Envelope)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onReceived = append(w.onReceived, hook)
		}
	}
}

// OnMessageHandled registers a hook called after a message was handled and
// acknowledged, with the envelope returned by the bus.
//
// Symfony: WorkerMessageHandledEvent.
func OnMessageHandled(hook func(ctx context.Context, env Envelope)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onHandled = append(w.onHandled, hook)
		}
	}
}

// OnMessageFailed registers a hook called when a message failed. willRetry
// tells whether a retry was scheduled; it is false when the message went to
// the failure transport, was dropped or was left unacknowledged.
//
// Symfony: WorkerMessageFailedEvent.
func OnMessageFailed(hook func(ctx context.Context, env Envelope, err error, willRetry bool)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onFailed = append(w.onFailed, hook)
		}
	}
}

// OnMessageRetried registers a hook called after a retry was scheduled, with
// the envelope that was sent: it carries the DelayStamp and the incremented
// RedeliveryStamp.
//
// Symfony: WorkerMessageRetriedEvent.
func OnMessageRetried(hook func(ctx context.Context, env Envelope)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onRetried = append(w.onRetried, hook)
		}
	}
}

// OnWorkerStarted registers a hook called when Run starts consuming.
//
// Symfony: WorkerStartedEvent.
func OnWorkerStarted(hook func(ctx context.Context)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onStarted = append(w.onStarted, hook)
		}
	}
}

// OnWorkerStopped registers a hook called when Run is about to return.
//
// Symfony: WorkerStoppedEvent.
func OnWorkerStopped(hook func(ctx context.Context)) WorkerOption {
	return func(w *Worker) {
		if hook != nil {
			w.onStopped = append(w.onStopped, hook)
		}
	}
}

// NewWorker returns a worker consuming the receivers, keyed by transport
// name, and dispatching what it receives on bus. Configuration mistakes (no
// receiver, nil bus, unknown name in WithReceiverOrder) are reported by Run.
func NewWorker(receivers map[string]Receiver, bus Bus, opts ...WorkerOption) *Worker {
	w := &Worker{
		receivers:        make(map[string]Receiver, len(receivers)),
		bus:              bus,
		strategies:       make(map[string]RetryStrategy),
		defaultStrategy:  DefaultRetryStrategy(),
		retrySenders:     make(map[string]Sender),
		sleep:            DefaultWorkerSleep,
		maxStale:         DefaultMaxStaleRedeliveries,
		recoverableLimit: DefaultRecoverableRetryLimit,
		clock:            SystemClock(),
	}
	for name, receiver := range receivers {
		if receiver != nil {
			w.receivers[name] = receiver
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(w)
		}
	}
	if w.logger == nil {
		w.logger = slog.Default()
	}

	// Resolve the polling order: the explicit names first, then the others
	// alphabetically.
	requested := w.order
	w.order = make([]string, 0, len(w.receivers))
	for _, name := range requested {
		if _, ok := w.receivers[name]; !ok {
			w.unknown = append(w.unknown, name)
			continue
		}
		if !slices.Contains(w.order, name) {
			w.order = append(w.order, name)
		}
	}
	rest := make([]string, 0, len(w.receivers))
	for name := range w.receivers {
		if !slices.Contains(w.order, name) {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	w.order = append(w.order, rest...)
	return w
}

// Stop asks a running worker to stop: Run returns once the message being
// handled, if any, is finished. It can be called from any goroutine or from a
// hook. It does nothing when the worker is not running, including when Run
// was started in another goroutine and has not begun yet: to stop a worker
// reliably from outside, cancel the context given to Run.
//
// Symfony: Worker::stop.
func (w *Worker) Stop() {
	w.mu.Lock()
	stop := w.stop
	w.mu.Unlock()
	if stop != nil {
		stop()
	}
}

type runState struct {
	received int
	failed   int
}

// Run consumes messages until ctx is cancelled, Stop is called or a limit is
// reached, and then returns nil. The message being handled when the stop is
// requested is finished first, with a context that is not cancelled, and
// acknowledged or rejected before Run returns.
//
// Run returns an error when the worker is misconfigured, when it already
// runs, or when a receiver fails to poll: that is an infrastructure problem
// which a supervisor restarting the worker handles better than a retry loop.
// A failing message never makes Run return an error.
func (w *Worker) Run(ctx context.Context) error {
	if !w.running.CompareAndSwap(false, true) {
		return ErrWorkerRunning
	}
	defer w.running.Store(false)

	if w.bus == nil {
		return errors.New("messenger: the worker has no bus")
	}
	if len(w.order) == 0 {
		return errors.New("messenger: the worker has no receiver")
	}
	if len(w.unknown) > 0 {
		return fmt.Errorf("messenger: WithReceiverOrder names unknown receivers: %s", strings.Join(w.unknown, ", "))
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.mu.Lock()
	w.stop = cancel
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.stop = nil
		w.mu.Unlock()
	}()

	// Hooks and the handling of a message must outlive the stop request.
	background := context.WithoutCancel(ctx)
	w.logger.Info("messenger: worker started", "transports", w.order)
	for _, hook := range w.onStarted {
		w.safely("OnWorkerStarted", func() { hook(background) })
	}
	defer func() {
		for _, hook := range w.onStopped {
			w.safely("OnWorkerStopped", func() { hook(background) })
		}
	}()

	start := w.clock.Now()
	state := &runState{}
	for {
		if reason := w.stopReason(ctx, state, start); reason != "" {
			w.logger.Info("messenger: worker stopped", "reason", reason, "received", state.received, "failed", state.failed)
			return nil
		}

		handledAny := false
		for _, name := range w.order {
			receiver := w.receivers[name]
			envelopes, getErr := receiver.Get(ctx)
			if getErr != nil {
				if ctx.Err() != nil {
					break
				}
				w.logger.Error("messenger: worker stopped: receiving failed", "transport", name, "error", getErr)
				return fmt.Errorf("messenger: receiving from transport %q: %w", name, getErr)
			}
			for i, env := range envelopes {
				handledAny = true
				if handleErr := w.handleSafely(background, name, receiver, env, state); handleErr != nil {
					return handleErr
				}
				if w.stopReason(ctx, state, start) != "" {
					if abandoned := len(envelopes) - i - 1; abandoned > 0 {
						w.logger.Warn("messenger: stopping with received messages left unhandled; the transport will redeliver them",
							"transport", name, "count", abandoned)
					}
					break
				}
			}
			// Start again from the first receiver after one of them had
			// messages, so that a busy low-priority transport cannot starve
			// a high-priority one.
			if handledAny {
				break
			}
		}

		if handledAny || ctx.Err() != nil {
			continue
		}
		if w.stopWhenEmpty {
			w.logger.Info("messenger: worker stopped", "reason", "receivers are empty", "received", state.received, "failed", state.failed)
			return nil
		}
		pause := w.sleep
		if w.timeLimit > 0 {
			pause = min(pause, max(w.timeLimit-w.clock.Now().Sub(start), 0))
		}
		// The error only says the stop was requested; the loop checks it.
		_ = w.clock.Sleep(ctx, pause)
	}
}

func (w *Worker) stopReason(ctx context.Context, state *runState, start time.Time) string {
	switch {
	case ctx.Err() != nil:
		return "stop requested"
	case w.limit > 0 && state.received >= w.limit:
		return "message limit reached"
	case w.failureLimit > 0 && state.failed >= w.failureLimit:
		return "failure limit reached"
	case w.timeLimit > 0 && w.clock.Now().Sub(start) >= w.timeLimit:
		return "time limit reached"
	}
	return ""
}

// safely runs a hook, containing its panics: a faulty observer must not
// change what happens to a message.
func (w *Worker) safely(hook string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			w.logger.Error("messenger: worker hook panicked", "hook", hook, "panic", fmt.Sprint(r))
		}
	}()
	fn()
}

// handleSafely turns a panic of the worker's own collaborators (a sender, a
// receiver, a retry strategy) into an error of Run. Handler panics never get
// here: they are recovered by dispatch and treated as a message failure.
func (w *Worker) handleSafely(ctx context.Context, name string, receiver Receiver, env Envelope, state *runState) (err error) {
	defer func() {
		if r := recover(); r != nil {
			w.logger.Error("messenger: worker stopped: panic while processing a message", "transport", name, "panic", fmt.Sprint(r))
			err = fmt.Errorf("messenger: panic while processing a message from transport %q: %v\n%s", name, r, debug.Stack())
		}
	}()
	w.handle(ctx, name, receiver, env, state)
	return nil
}

// deliveryStamp identifies one delivery of one envelope by the worker. It
// tells the envelope the worker dispatched apart from the envelope of another
// message that a handler or a middleware dispatched while handling it.
type deliveryStamp struct{ token *byte }

// handle processes one received envelope. ctx is never cancelled by the stop
// request.
func (w *Worker) handle(ctx context.Context, name string, receiver Receiver, env Envelope, state *runState) {
	state.received++
	received := env.With(ReceivedStamp{TransportName: name}, ConsumedByWorkerStamp{}, deliveryStamp{token: new(byte)})
	for _, hook := range w.onReceived {
		w.safely("OnMessageReceived", func() { hook(ctx, received) })
	}

	if undecodable, ok := env.Message().(UndecodableMessage); ok {
		state.failed++
		w.handleUndecodable(ctx, name, receiver, env, received, undecodable)
		return
	}
	if stale, ok := Last[StaleRedeliveryStamp](env); ok && w.maxStale >= 0 && stale.Count > w.maxStale {
		state.failed++
		w.fail(ctx, name, receiver, env, received, UnrecoverableError(&TooManyRedeliveriesError{Count: stale.Count, Max: w.maxStale}))
		return
	}

	w.logger.Debug("messenger: received message", w.attrs(name, received)...)
	handled, err := w.dispatch(ctx, received)
	if err != nil {
		state.failed++
		w.fail(ctx, name, receiver, env, received, err)
		return
	}
	if ackErr := receiver.Ack(ctx, env); ackErr != nil {
		w.logger.Error("messenger: message handled but not acknowledged; it may be delivered again",
			append(w.attrs(name, received), "error", ackErr)...)
	} else {
		w.logger.Debug("messenger: message handled", w.attrs(name, received)...)
	}
	for _, hook := range w.onHandled {
		w.safely("OnMessageHandled", func() { hook(ctx, handled) })
	}
}

// dispatch runs the envelope through the bus, converting a panic that escaped
// the handle middleware (a panicking middleware, for instance) into an error.
func (w *Worker) dispatch(ctx context.Context, env Envelope) (handled Envelope, err error) {
	if w.handlerTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.handlerTimeout)
		defer cancel()
	}
	defer func() {
		if r := recover(); r != nil {
			handled, err = env, &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return w.bus.Dispatch(ctx, env)
}

// fail decides what happens to a message whose handling returned err:
// retry, failure transport, or drop. original is the envelope as received,
// which is what the receiver must be given back; received is the dispatched
// one.
func (w *Worker) fail(ctx context.Context, name string, receiver Receiver, original, received Envelope, err error) {
	// After a partial success the error carries the envelope with the
	// HandledStamps of the handlers that must not run again. The error may
	// also be the failure of another message, dispatched while handling this
	// one: only the envelope of this very delivery is taken over.
	failed := received
	var handlerErr *HandlerFailedError
	if errors.As(err, &handlerErr) {
		delivery, _ := Last[deliveryStamp](received)
		if own, ok := Last[deliveryStamp](handlerErr.Envelope); ok && own == delivery {
			failed = handlerErr.Envelope
		}
	}
	now := w.clock.Now()
	base := stripDeliveryStamps(failed).With(newErrorDetailsStamp(err, now))
	attrs := append(w.attrs(name, failed), "error", err)

	retryCopyLost := false
	strategy := w.strategyFor(name)
	if w.shouldRetry(strategy, failed, err) {
		if sender := w.retrySenderFor(name, receiver); sender == nil {
			w.logger.Warn("messenger: message is retryable but its transport has no retry sender; not retrying", attrs...)
		} else {
			delay := max(strategy.WaitingTime(failed, err), 0)
			retry := WithoutAll[RedeliveryStamp](base).With(
				DelayStamp{Delay: delay},
				RedeliveryStamp{RetryCount: RetryCount(failed) + 1, RedeliveredAt: now},
			)
			sent, sendErr := sender.Send(ctx, retry)
			if sendErr == nil {
				w.logger.Warn("messenger: message failed, retrying", append(attrs, "delay", delay, "retry", RetryCount(failed)+1)...)
				w.fireFailed(ctx, failed, err, true)
				for _, hook := range w.onRetried {
					w.safely("OnMessageRetried", func() { hook(ctx, sent) })
				}
				// The retry copy is stored: the original can go.
				w.reject(ctx, name, receiver, original)
				return
			}
			retryCopyLost = true
			w.logger.Error("messenger: the retry of a failed message could not be sent", append(attrs, "send_error", sendErr)...)
		}
	}

	switch {
	case w.failureSender != nil:
		parked := WithoutAll[RedeliveryStamp](base)
		if !Has[SentToFailureTransportStamp](parked) {
			parked = parked.With(SentToFailureTransportStamp{OriginalReceiverName: name})
		}
		if _, sendErr := w.failureSender.Send(ctx, parked); sendErr != nil {
			// Nothing holds a copy: keep the original in its transport.
			w.logger.Error("messenger: failed message could not be sent to the failure transport; leaving it unacknowledged for redelivery",
				append(attrs, "send_error", sendErr)...)
			w.fireFailed(ctx, failed, err, false)
			return
		}
		w.logger.Error("messenger: message failed and was sent to the failure transport", attrs...)
	case retryCopyLost:
		w.logger.Error("messenger: no failure transport is configured; leaving the failed message unacknowledged for redelivery", attrs...)
		w.fireFailed(ctx, failed, err, false)
		return
	default:
		w.logger.Error("messenger: message failed and no failure transport is configured; the message is dropped", attrs...)
	}
	w.fireFailed(ctx, failed, err, false)
	w.reject(ctx, name, receiver, original)
}

// handleUndecodable deals with a payload the receiver could not decode. It is
// never dispatched and never retried: it is parked raw in the failure
// transport when possible, then rejected.
func (w *Worker) handleUndecodable(ctx context.Context, name string, receiver Receiver, original, received Envelope, message UndecodableMessage) {
	err := message.Err
	if err == nil {
		err = &MessageDecodingFailedError{Err: errors.New("undecodable payload")}
	}
	attrs := []any{"transport", name, "payload_bytes", len(message.Payload), "error", err}
	if id, ok := Last[TransportMessageIDStamp](original); ok {
		attrs = append(attrs, "id", id.ID)
	}

	if raw, ok := w.failureSender.(RawSender); ok {
		reason := fmt.Sprintf("received from transport %q: %v", name, err)
		if sendErr := raw.SendRaw(ctx, message.Payload, reason); sendErr != nil {
			w.logger.Error("messenger: undecodable message could not be sent to the failure transport; leaving it unacknowledged for redelivery",
				append(attrs, "send_error", sendErr)...)
			w.fireFailed(ctx, received, err, false)
			return
		}
		w.logger.Error("messenger: undecodable message was sent to the failure transport", attrs...)
	} else {
		w.logger.Error("messenger: undecodable message is dropped: no failure transport able to store a raw payload is configured", attrs...)
	}
	w.fireFailed(ctx, received, err, false)
	w.reject(ctx, name, receiver, original)
}

func (w *Worker) fireFailed(ctx context.Context, env Envelope, err error, willRetry bool) {
	for _, hook := range w.onFailed {
		w.safely("OnMessageFailed", func() { hook(ctx, env, err, willRetry) })
	}
}

func (w *Worker) reject(ctx context.Context, name string, receiver Receiver, env Envelope) {
	if err := receiver.Reject(ctx, env); err != nil {
		w.logger.Error("messenger: failed message could not be removed from its transport; it may be delivered again",
			append(w.attrs(name, env), "error", err)...)
	}
}

func (w *Worker) strategyFor(name string) RetryStrategy {
	if strategy, ok := w.strategies[name]; ok {
		return strategy
	}
	return w.defaultStrategy
}

func (w *Worker) retrySenderFor(name string, receiver Receiver) Sender {
	if sender, ok := w.retrySenders[name]; ok {
		return sender
	}
	if sender, ok := receiver.(Sender); ok {
		return sender
	}
	return nil
}

func (w *Worker) shouldRetry(strategy RetryStrategy, env Envelope, err error) bool {
	switch classifyFailure(err) {
	case retryNever:
		return false
	case retryForced:
		// Retried past the strategy's limit, but not forever.
		return strategy.IsRetryable(env, err) || RetryCount(env) < w.recoverableLimit
	default:
		return strategy.IsRetryable(env, err)
	}
}

func (w *Worker) attrs(name string, env Envelope) []any {
	attrs := []any{"transport", name, "message", fmt.Sprintf("%T", env.Message())}
	if id, ok := Last[TransportMessageIDStamp](env); ok {
		attrs = append(attrs, "id", id.ID)
	}
	if retries := RetryCount(env); retries > 0 {
		attrs = append(attrs, "retry_count", retries)
	}
	return attrs
}

// stripDeliveryStamps removes the stamps describing the delivery that just
// failed, before the message is sent again. HandledStamp is kept on purpose.
func stripDeliveryStamps(env Envelope) Envelope {
	out := make([]Stamp, 0, len(env.stamps))
	for _, stamp := range env.stamps {
		switch stamp.(type) {
		case ReceivedStamp, ConsumedByWorkerStamp, SentStamp, DelayStamp, ErrorDetailsStamp,
			TransportMessageIDStamp, StaleRedeliveryStamp, fileClaimStamp, deliveryStamp:
			continue
		}
		out = append(out, stamp)
	}
	return Envelope{message: env.message, stamps: out}
}

const (
	maxErrorMessageBytes = 8 << 10
	maxErrorStackBytes   = 16 << 10
)

func newErrorDetailsStamp(err error, at time.Time) ErrorDetailsStamp {
	cause := err
	var handlerErr *HandlerFailedError
	if errors.As(err, &handlerErr) && len(handlerErr.Failures) > 0 {
		cause = handlerErr.Failures[0].Err
	}
	// The retry markers say nothing about what went wrong.
	for {
		switch marker := cause.(type) {
		case *unrecoverableError:
			cause = marker.err
			continue
		case *recoverableError:
			cause = marker.err
			continue
		}
		break
	}
	stamp := ErrorDetailsStamp{
		Message:    truncate(err.Error(), maxErrorMessageBytes),
		ErrorType:  fmt.Sprintf("%T", cause),
		OccurredAt: at,
	}
	var panicErr *PanicError
	if errors.As(err, &panicErr) {
		stamp.Stack = truncate(string(panicErr.Stack), maxErrorStackBytes)
	}
	return stamp
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}
