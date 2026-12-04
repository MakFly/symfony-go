package messenger_test

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/MakFly/symfony-go/messenger"
)

type SendWelcomeEmail struct {
	UserID int `json:"user_id"`
}

// Example wires a bus that routes a message to an asynchronous transport,
// then a worker that consumes it.
func Example() {
	ctx := context.Background()

	handlers := messenger.NewHandlerRegistry()
	messenger.Handle(handlers, func(_ context.Context, m SendWelcomeEmail) error {
		fmt.Println("welcome email sent to user", m.UserID)
		return nil
	}, messenger.HandlerName("send-welcome-email"))

	types := messenger.NewTypeRegistry()
	if err := messenger.RegisterMessage[SendWelcomeEmail](types, "app.send_welcome_email"); err != nil {
		panic(err)
	}
	// "file:///var/spool/app/async" would make it durable.
	async, err := messenger.NewTransportFromDSN("in-memory://?serialize=true",
		messenger.TransportOptions{Serializer: messenger.NewJSONSerializer(types)})
	if err != nil {
		panic(err)
	}

	routing := messenger.NewRouting()
	messenger.Route[SendWelcomeEmail](routing, "async")

	bus := messenger.NewBus(
		messenger.AddBusNameStampMiddleware("messenger.bus.default"),
		messenger.SendMessageMiddleware(routing, messenger.SenderMap{"async": async}),
		messenger.HandleMessageMiddleware(handlers),
	)

	env, err := bus.Dispatch(ctx, SendWelcomeEmail{UserID: 42})
	if err != nil {
		panic(err)
	}
	sent, _ := messenger.Last[messenger.SentStamp](env)
	fmt.Println("dispatched to", sent.SenderName)

	// In the consumer process. WithStopWhenEmpty makes the example terminate;
	// a real worker runs until its context is cancelled.
	worker := messenger.NewWorker(map[string]messenger.Receiver{"async": async}, bus,
		messenger.WithStopWhenEmpty(),
		messenger.WithLogger(slog.New(slog.DiscardHandler)),
	)
	if err := worker.Run(ctx); err != nil {
		panic(err)
	}

	// Output:
	// dispatched to async
	// welcome email sent to user 42
}

// ExampleResult reads the value returned by a handler, the way a query bus
// is used.
func ExampleResult() {
	type GetGreeting struct{ Name string }

	handlers := messenger.NewHandlerRegistry()
	messenger.HandleResult(handlers, func(_ context.Context, q GetGreeting) (string, error) {
		return "Hello, " + q.Name + "!", nil
	})
	bus := messenger.NewBus(messenger.HandleMessageMiddleware(handlers))

	env, err := bus.Dispatch(context.Background(), GetGreeting{Name: "Fabien"})
	if err != nil {
		panic(err)
	}
	greeting, err := messenger.Result[string](env)
	if err != nil {
		panic(err)
	}
	fmt.Println(greeting)

	// Output:
	// Hello, Fabien!
}
