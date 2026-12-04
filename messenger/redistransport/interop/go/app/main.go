// The Symfony Go side of the Redis interoperability check: it consumes what
// the Symfony PHP application publishes on Redis streams, publishes what
// the PHP application consumes, and shares a consumer group with a PHP
// worker. Each handler prints one line that run.sh counts.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messengerbundle"
)

// OrderPaid is App\Message\OrderPaid: the JSON names are the PHP properties.
type OrderPaid struct {
	OrderID     int    `json:"orderId"`
	Email       string `json:"email"`
	AmountCents int    `json:"amountCents"`
}

// ReceiptSent is App\Message\ReceiptSent.
type ReceiptSent struct {
	OrderID   int    `json:"orderId"`
	ReceiptID string `json:"receiptId"`
}

// Job is App\Message\Job.
type Job struct {
	ID int `json:"id"`
}

type Handlers struct{ bus messenger.Bus }

func NewHandlers(bus messenger.Bus) *Handlers { return &Handlers{bus: bus} }

// RegisterHandlers implements messengerbundle.Handler.
func (h *Handlers) RegisterHandlers(r *messenger.HandlerRegistry) {
	messenger.Handle(r, func(ctx context.Context, m OrderPaid) error {
		fmt.Printf("HANDLED go OrderPaid %d %s %d\n", m.OrderID, m.Email, time.Now().UnixMilli())
		_, err := h.bus.Dispatch(ctx, ReceiptSent{OrderID: m.OrderID, ReceiptID: fmt.Sprintf("rcpt_%d", m.OrderID)})
		return err
	})
	messenger.Handle(r, func(ctx context.Context, m Job) error {
		time.Sleep(20 * time.Millisecond)
		fmt.Printf("HANDLED go Job %d\n", m.ID)
		return nil
	})
}

// newSendCommand is app:send receipt|job <from> [<to>] [--delay=ms].
func newSendCommand(bus messenger.Bus) console.Command {
	return console.NewCommand("app:send", "Dispatches messages: receipt or job, ids from..to", func(ctx context.Context, in *console.Input, out *console.Output) error {
		from, err := strconv.Atoi(in.Argument("from"))
		if err != nil {
			return err
		}
		to := from
		if in.Argument("to") != "" {
			if to, err = strconv.Atoi(in.Argument("to")); err != nil {
				return err
			}
		}
		delay, err := in.OptionInt("delay")
		if err != nil {
			return err
		}
		var stamps []messenger.Stamp
		if delay > 0 {
			stamps = append(stamps, messenger.DelayStamp{Delay: time.Duration(delay) * time.Millisecond})
		}
		for id := from; id <= to; id++ {
			var message any
			switch in.Argument("type") {
			case "receipt":
				message = ReceiptSent{OrderID: id, ReceiptID: fmt.Sprintf("rcpt_%d", id)}
			case "job":
				message = Job{ID: id}
			default:
				return fmt.Errorf("unknown type %q", in.Argument("type"))
			}
			if _, err := bus.Dispatch(ctx, message, stamps...); err != nil {
				return err
			}
		}
		out.Writeln(fmt.Sprintf("SENT %s %d..%d delay=%d at=%d", in.Argument("type"), from, to, delay, time.Now().UnixMilli()))
		return nil
	}).
		AddArgument("type", console.ArgRequired, "receipt or job").
		AddArgument("from", console.ArgRequired, "First id").
		AddArgument("to", console.ArgOptional, "Last id (default: from)").
		AddOption("delay", "", console.ValueRequired, "Delay in milliseconds", "0")
}

func newKernel(env string, debug bool) *framework.Kernel {
	dsn := os.Getenv("REDIS_DSN") // redis://redis:6379
	return framework.NewKernel(env, debug, framework.Options{
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
				}),
				messengerbundle.New(func(cfg *messengerbundle.Config) {
					cfg.Transport("go", dsn+"/go")
					cfg.Transport("php", dsn+"/php")
					// The group shared with the PHP worker: a consumer name
					// of its own.
					cfg.Transport("shared", dsn+"/shared/symfony/"+os.Getenv("CONSUMER"))
					cfg.Transport("failed", dsn+"/failed")
					cfg.FailureTransport = "failed"

					messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
					messengerbundle.PHPClass[ReceiptSent](cfg, `App\Message\ReceiptSent`)
					messengerbundle.PHPClass[Job](cfg, `App\Message\Job`)
					messengerbundle.Route[ReceiptSent](cfg, "php")
					messengerbundle.Route[Job](cfg, "shared")
				}),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(NewHandlers)
			services.Register(newSendCommand, di.Named("console.command.app_send"))
		},
	})
}

func main() {
	framework.Run(newKernel)
}
