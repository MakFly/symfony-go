// The Symfony Go side of the example: an integration service that consumes
// the messages a Symfony PHP application publishes, calls a third-party
// provider, and answers with a message the PHP application consumes.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	// One driver per database the example can run on; DATABASE_URL picks.
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpclient"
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

// ReceiptHandler asks the provider for a receipt when an order is paid.
type ReceiptHandler struct {
	provider *httpclient.Client
	bus      messenger.Bus
	logger   *slog.Logger
}

func NewReceiptHandler(provider *httpclient.Client, bus messenger.Bus, logger *slog.Logger) *ReceiptHandler {
	return &ReceiptHandler{provider: provider, bus: bus, logger: logger}
}

// RegisterHandlers implements messengerbundle.Handler.
func (h *ReceiptHandler) RegisterHandlers(r *messenger.HandlerRegistry) {
	messenger.Handle(r, h.onOrderPaid)
}

func (h *ReceiptHandler) onOrderPaid(ctx context.Context, order OrderPaid) error {
	// The key is derived from the order: the message may be delivered
	// twice, the provider must not issue two receipts.
	resp, err := h.provider.Post(ctx, "receipts",
		httpclient.JSON(map[string]any{"orderId": order.OrderID, "email": order.Email, "amountCents": order.AmountCents}),
		httpclient.IdempotencyKey(fmt.Sprintf("order-%d", order.OrderID)),
	)
	if err != nil {
		var status *httpclient.StatusError
		if errors.As(err, &status) && status.Response.StatusCode < 500 && status.Response.StatusCode != 429 {
			// The provider refused the request: trying again cannot help.
			return messenger.UnrecoverableError(err)
		}
		return err
	}
	var receipt struct {
		ReceiptID string `json:"receiptId"`
	}
	if err := resp.JSON(&receipt); err != nil {
		return err
	}
	h.logger.Info("receipt issued", "order", order.OrderID, "receipt", receipt.ReceiptID, "attempts", resp.Attempts)

	_, err = h.bus.Dispatch(ctx, ReceiptSent{OrderID: order.OrderID, ReceiptID: receipt.ReceiptID})
	return err
}

func newKernel(env string, debug bool) *framework.Kernel {
	return framework.NewKernel(env, debug, framework.Options{
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
				}),
				databasebundle.New(), // DATABASE_URL: the database of the Symfony PHP application
				messengerbundle.New(func(cfg *messengerbundle.Config) {
					// Two queues of the same messenger_messages table.
					cfg.Transport("go", "doctrine://default?queue_name=go")
					cfg.Transport("php", "doctrine://default?queue_name=php")
					cfg.Transport("failed", "doctrine://default?queue_name=failed")
					cfg.FailureTransport = "failed"

					messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
					messengerbundle.PHPClass[ReceiptSent](cfg, `App\Message\ReceiptSent`)
					messengerbundle.Route[ReceiptSent](cfg, "php")
				}),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(func(logger *slog.Logger) (*httpclient.Client, error) {
				return httpclient.New(
					httpclient.WithBaseURI(os.Getenv("PROVIDER_URL")),
					httpclient.WithBearer(os.Getenv("PROVIDER_TOKEN")),
					httpclient.WithTimeout(5*time.Second),
					httpclient.WithRetry(httpclient.Retry{MaxRetries: 3, Delay: 200 * time.Millisecond, Multiplier: 2, MaxDelay: 5 * time.Second, Jitter: 0.1}),
					httpclient.WithCircuitBreaker(httpclient.Breaker{FailureThreshold: 5, OpenFor: 30 * time.Second}),
					httpclient.WithLogger(logger),
				)
			})
			services.Register(NewReceiptHandler)
		},
	})
}

func main() {
	framework.Run(newKernel)
}
