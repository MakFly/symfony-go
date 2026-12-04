// The Symfony Go side of the interoperability check: it consumes what a
// Symfony PHP application publishes on RabbitMQ and publishes what the PHP
// application consumes, through the AMQP transport of this repository.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/amqptransport"
	"github.com/MakFly/symfony-go/messengerbundle"
)

// OrderPaid is App\Message\OrderPaid: the JSON names are the PHP properties.
type OrderPaid struct {
	OrderID  int   `json:"orderId"`
	SentAtMs int64 `json:"sentAtMs"`
}

// ReceiptSent is App\Message\ReceiptSent.
type ReceiptSent struct {
	OrderID  int   `json:"orderId"`
	SentAtMs int64 `json:"sentAtMs"`
}

// OrderHandler prints what it receives, and when, for run.sh to check.
type OrderHandler struct {
	mu       sync.Mutex
	attempts map[int]int
}

func NewOrderHandler() *OrderHandler { return &OrderHandler{attempts: map[int]int{}} }

// RegisterHandlers implements messengerbundle.Handler.
func (h *OrderHandler) RegisterHandlers(r *messenger.HandlerRegistry) {
	messenger.Handle(r, h.onOrderPaid)
}

func (h *OrderHandler) onOrderPaid(_ context.Context, order OrderPaid) error {
	h.mu.Lock()
	h.attempts[order.OrderID]++
	attempt := h.attempts[order.OrderID]
	h.mu.Unlock()
	fmt.Printf("GO received OrderPaid order=%d attempt=%d elapsed_ms=%d\n", order.OrderID, attempt, time.Now().UnixMilli()-order.SentAtMs)
	// Order 43 fails once: the Go worker retries it through a delay queue.
	if order.OrderID == 43 && attempt == 1 {
		return errors.New("order 43 fails on its first attempt")
	}
	return nil
}

// newSendCommand dispatches OrderPaid (to the queue Go consumes) or
// ReceiptSent (to the queue PHP consumes), possibly delayed.
func newSendCommand(bus messenger.Bus) console.Command {
	return console.NewCommand("app:send", "Dispatches OrderPaid or ReceiptSent", func(ctx context.Context, in *console.Input, out *console.Output) error {
		id, err := strconv.Atoi(in.Argument("id"))
		if err != nil {
			return errors.New("the id must be a number")
		}
		now := time.Now().UnixMilli()
		var message any
		switch in.Argument("kind") {
		case "order":
			message = OrderPaid{OrderID: id, SentAtMs: now}
		case "receipt":
			message = ReceiptSent{OrderID: id, SentAtMs: now}
		default:
			return errors.New("kind must be order or receipt")
		}
		delay, err := in.OptionInt("delay")
		if err != nil {
			return err
		}
		if _, err := bus.Dispatch(ctx, message, messenger.DelayStamp{Delay: time.Duration(delay) * time.Millisecond}); err != nil {
			return err
		}
		out.Writeln(fmt.Sprintf("GO dispatched %T %d delay_ms=%d", message, id, delay))
		return nil
	}).
		AddArgument("kind", console.ArgRequired, "order or receipt").
		AddArgument("id", console.ArgRequired, "The order number").
		AddOption("delay", "", console.ValueRequired, "Delay in milliseconds", "0")
}

func newKernel(env string, debug bool) *framework.Kernel {
	amqpURL := os.Getenv("AMQP_URL")
	return framework.NewKernel(env, debug, framework.Options{
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
				}),
				messengerbundle.New(func(cfg *messengerbundle.Config) {
					cfg.TransportFactory("amqp", amqptransport.Factory)
					// The DSNs of the PHP application.
					cfg.Transport("to_go", amqpURL+"/%2f/to_go")
					cfg.Transport("from_go", amqpURL+"/%2f/from_go")
					cfg.Transport("failed", amqpURL+"/%2f/failed")
					cfg.FailureTransport = "failed"
					// One second between attempts, no jitter: the retry goes
					// through delay_to_go_to_go_1000_retry, a name run.sh checks.
					cfg.Retry = messenger.NewMultiplierRetryStrategy(3, time.Second, 1, 0, 0)

					messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
					messengerbundle.PHPClass[ReceiptSent](cfg, `App\Message\ReceiptSent`)
					messengerbundle.Route[OrderPaid](cfg, "to_go")
					messengerbundle.Route[ReceiptSent](cfg, "from_go")
				}),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(NewOrderHandler)
			services.Register(newSendCommand, di.Named("console.command.app_send"))
		},
	})
}

func main() {
	framework.Run(newKernel)
}
