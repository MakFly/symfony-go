// Package command holds the console commands of the application.
// Symfony: src/Command/.
package command

import (
	"context"
	"strings"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/skeleton/app/src/service"
)

// GreetCommand is run with: bin/console app:greet Fabien --shout
type GreetCommand struct {
	greeter *service.Greeter
}

// NewGreetCommand is registered in config/services.go.
func NewGreetCommand(greeter *service.Greeter) *GreetCommand {
	return &GreetCommand{greeter: greeter}
}

// Configure declares the name, arguments and options of the command.
// Symfony: #[AsCommand] and configure().
func (c *GreetCommand) Configure(def *console.Definition) {
	def.SetName("app:greet").
		SetDescription("Greet someone").
		AddArgument("name", console.ArgOptional, "Who to greet", "World").
		AddOption("shout", "s", console.ValueNone, "Greet in upper case")
}

// Execute runs the command. Returning an error makes it fail with exit
// code 1. Symfony: execute().
func (c *GreetCommand) Execute(_ context.Context, in *console.Input, out *console.Output) error {
	message := c.greeter.Greet(in.Argument("name"))
	if in.OptionBool("shout") {
		message = strings.ToUpper(message)
	}
	console.NewStyle(in, out).Success(message)
	return nil
}
