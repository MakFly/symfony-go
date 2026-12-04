package console_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakFly/symfony-go/console"
)

func ExampleCommandTester() {
	cmd := console.NewCommand("app:greet", "Greets someone", func(_ context.Context, in *console.Input, out *console.Output) error {
		greeting := "Hello " + in.Argument("name")
		if in.OptionBool("yell") {
			greeting = strings.ToUpper(greeting)
		}
		out.Writeln("<info>" + console.Escape(greeting) + "</info>")
		return nil
	}).
		AddArgument("name", console.ArgRequired, "Who to greet").
		AddOption("yell", "y", console.ValueNone, "Shout")

	tester := console.NewCommandTester(cmd)
	code := tester.Execute(context.Background(), "Fabien", "--yell")
	fmt.Print(tester.Display())
	fmt.Println("exit status:", code)

	code = tester.Execute(context.Background())
	fmt.Println(tester.Err())
	fmt.Println("exit status:", code)

	// Output:
	// HELLO FABIEN
	// exit status: 0
	// Not enough arguments (missing: "name").
	// exit status: 1
}

func ExampleApplication_Run() {
	app := console.NewApplication("Acme", "1.0.0")
	app.Add(console.NewCommand("debug:router", "Displays current routes", func(_ context.Context, _ *console.Input, out *console.Output) error {
		out.Writeln("3 routes")
		return nil
	}))

	tester := console.NewApplicationTester(app)
	tester.Run(context.Background(), "deb:rou") // abbreviations work as in Symfony
	fmt.Print(tester.Display())

	tester.Run(context.Background(), "--version")
	fmt.Print(tester.Display())

	// Output:
	// 3 routes
	// Acme 1.0.0
}

func ExampleEscape() {
	out := console.NewOutput(&printer{}, nil, false)
	userInput := "<error>not a tag</error>"
	out.Writeln("<info>Received:</info> " + console.Escape(userInput))

	// Output:
	// Received: <error>not a tag</error>
}

func ExampleParameterOption() {
	args := []string{"cache:clear", "--env=prod", "--no-debug"}
	fmt.Println(console.ParameterOption(args, []string{"--env", "-e"}, "dev"))
	fmt.Println(console.HasParameterOption(args, "--no-debug"))

	// Output:
	// prod
	// true
}

// printer writes to the standard output seen by the example runner.
type printer struct{}

func (printer) Write(p []byte) (int, error) { return fmt.Print(string(p)) }
