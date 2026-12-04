package sqlitetest

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messengerbundle"
)

type orderPaid struct {
	OrderID int `json:"orderId"`
}

type orderHandler struct{ handled []int }

func (h *orderHandler) RegisterHandlers(r *messenger.HandlerRegistry) {
	messenger.Handle(r, func(_ context.Context, m orderPaid) error {
		h.handled = append(h.handled, m.OrderID)
		return nil
	})
}

// An application wiring the doctrine:// transport through its bundles: the
// message is stored in the database of the DatabaseBundle, in Symfony's
// format, and consumed by messenger:consume.
func TestDoctrineTransportThroughTheBundles(t *testing.T) {
	handler := &orderHandler{}
	kernel := framework.NewKernel("test", true, framework.Options{
		ProjectDir: t.TempDir(),
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Secret = "a-long-random-secret-for-tests"
					cfg.Logger = slog.New(slog.DiscardHandler)
				}),
				databasebundle.New(func(cfg *databasebundle.Config) { cfg.URL = "sqlite:var/app.db" }),
				messengerbundle.New(func(cfg *messengerbundle.Config) {
					cfg.Transport("go", "doctrine://default?queue_name=go")
					messengerbundle.Route[orderPaid](cfg, "go")
					messengerbundle.PHPClass[orderPaid](cfg, `App\Message\OrderPaid`)
				}),
			}
		},
		Services: func(services *di.Builder) { services.Set(handler) },
	})
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	if err := kernel.Boot(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bus, err := di.Get[messenger.Bus](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(ctx, orderPaid{OrderID: 42}); err != nil {
		t.Fatal(err)
	}
	if len(handler.handled) != 0 {
		t.Fatal("the message must wait for the worker")
	}

	db, err := di.Get[*database.DB](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		QueueName string
		Body      string
		Headers   string
	}
	rows, err := database.Select[stored](ctx, db, "SELECT queue_name, body, headers FROM messenger_messages")
	if err != nil || len(rows) != 1 || rows[0].QueueName != "go" || rows[0].Body != `{"orderId":42}` || !strings.Contains(rows[0].Headers, `"type":"App\\Message\\OrderPaid"`) {
		t.Fatalf("rows = %+v, %v", rows, err)
	}

	command, err := di.GetNamed[console.Command](kernel.Container(), "console.command.messenger_consume")
	if err != nil {
		t.Fatal(err)
	}
	tester := console.NewCommandTester(command)
	if code := tester.Execute(ctx, "--stop-when-empty"); code != 0 {
		t.Fatalf("messenger:consume: %d %s%s", code, tester.Display(), tester.ErrorDisplay())
	}
	if len(handler.handled) != 1 || handler.handled[0] != 42 {
		t.Fatalf("handled = %v", handler.handled)
	}
	if rows, _ := database.Select[stored](ctx, db, "SELECT queue_name, body, headers FROM messenger_messages"); len(rows) != 0 {
		t.Fatalf("the handled message must be deleted: %+v", rows)
	}
}
