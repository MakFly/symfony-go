package console

import (
	"context"
	"fmt"
)

// Exit statuses, mirroring Command::SUCCESS, Command::FAILURE and
// Command::INVALID.
const (
	// ExitSuccess is the status of a command that returned nil.
	ExitSuccess = 0
	// ExitFailure is the status of a command that returned an error.
	ExitFailure = 1
	// ExitInvalid is the conventional status for incorrect usage. Return it
	// with Exit(console.ExitInvalid).
	ExitInvalid = 2
)

// Command is a console command. It is the equivalent of a Symfony class
// extending Command.
//
// Configure is called exactly once, when the command is added to an
// [Application], and must at least set the command name. Execute runs the
// command: returning nil exits with status 0 and returning an error exits
// with status 1 after the error has been rendered on the error output. Use
// [Exit] or [ExitWith] to choose another status.
type Command interface {
	Configure(def *Definition)
	Execute(ctx context.Context, in *Input, out *Output) error
}

// Initializer is an optional interface a [Command] may implement. Initialize
// runs after the input has been parsed but before it is validated, like
// Symfony's Command::initialize().
type Initializer interface {
	Initialize(ctx context.Context, in *Input, out *Output) error
}

// Interactor is an optional interface a [Command] may implement. Interact
// runs only when the input is interactive, before required arguments are
// validated, so it can ask for missing values and store them with
// [Input.SetArgument] or [Input.SetOption]. It is the equivalent of Symfony's
// Command::interact().
type Interactor interface {
	Interact(ctx context.Context, in *Input, out *Output) error
}

// FuncCommand is a [Command] built from a function with [NewCommand]. Its
// chainable methods mirror those of [Definition].
type FuncCommand struct {
	def Definition
	run func(ctx context.Context, in *Input, out *Output) error
}

// NewCommand returns an inline command, handy for small commands that do not
// deserve their own type:
//
//	app.Add(console.NewCommand("app:ping", "Replies pong", func(ctx context.Context, in *console.Input, out *console.Output) error {
//		out.Writeln("pong")
//		return nil
//	}).AddOption("loud", "l", console.ValueNone, "Shout"))
//
// It panics when the name is invalid or run is nil.
func NewCommand(name, description string, run func(ctx context.Context, in *Input, out *Output) error) *FuncCommand {
	if run == nil {
		panic(fmt.Sprintf("console: NewCommand(%q) requires a non-nil run function.", name))
	}
	c := &FuncCommand{run: run}
	c.def.SetName(name).SetDescription(description)
	return c
}

// AddArgument declares an argument. See [Definition.AddArgument].
func (c *FuncCommand) AddArgument(name string, mode ArgumentMode, description string, defaultValue ...any) *FuncCommand {
	c.def.AddArgument(name, mode, description, defaultValue...)
	return c
}

// AddOption declares an option. See [Definition.AddOption].
func (c *FuncCommand) AddOption(name, shortcut string, mode OptionMode, description string, defaultValue ...any) *FuncCommand {
	c.def.AddOption(name, shortcut, mode, description, defaultValue...)
	return c
}

// SetHelp sets the long help text. See [Definition.SetHelp].
func (c *FuncCommand) SetHelp(s string) *FuncCommand {
	c.def.SetHelp(s)
	return c
}

// SetAliases sets the command aliases. See [Definition.SetAliases].
func (c *FuncCommand) SetAliases(aliases ...string) *FuncCommand {
	c.def.SetAliases(aliases...)
	return c
}

// SetHidden hides the command from the list command. See
// [Definition.SetHidden].
func (c *FuncCommand) SetHidden(hidden bool) *FuncCommand {
	c.def.SetHidden(hidden)
	return c
}

// Configure implements [Command].
func (c *FuncCommand) Configure(def *Definition) { def.copyFrom(&c.def) }

// Execute implements [Command].
func (c *FuncCommand) Execute(ctx context.Context, in *Input, out *Output) error {
	return c.run(ctx, in, out)
}

// ExitError is an error carrying the exit status a command wants. Build it
// with [Exit] or [ExitWith]; [Application.Run] detects it with errors.As.
type ExitError struct {
	// Code is the requested exit status.
	Code int
	// Err is the error to render before exiting, or nil to exit silently.
	Err error
}

// Error implements error.
func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// Unwrap returns the wrapped error, if any.
func (e *ExitError) Unwrap() error { return e.Err }

// Exit returns an error that makes the application exit with the given status
// without printing anything. Exit(0) is a success.
func Exit(code int) error { return &ExitError{Code: code} }

// ExitWith returns an error that renders err on the error output and makes
// the application exit with the given status. As in Symfony, a zero status
// combined with a non-nil error is reported as status 1.
func ExitWith(code int, err error) error { return &ExitError{Code: code, Err: err} }

// InputError reports invalid command-line input: an unknown option, a missing
// argument, and so on. The application renders it followed by the command
// synopsis. Commands may return one, typically built with [NewInputError], to
// get the same rendering for their own validation.
type InputError struct {
	// Message is the user-facing message, in Symfony's wording.
	Message string
}

// NewInputError returns an [InputError] with a formatted message.
func NewInputError(format string, a ...any) *InputError {
	return &InputError{Message: fmt.Sprintf(format, a...)}
}

// Error implements error.
func (e *InputError) Error() string { return e.Message }

// CommandNotFoundError is returned by [Application.Find] when a command or
// namespace does not exist or is ambiguous (Symfony:
// CommandNotFoundException and NamespaceNotFoundException).
type CommandNotFoundError struct {
	// Message is the user-facing message, suggestions included.
	Message string
	// Alternatives lists the command or namespace names that were suggested.
	Alternatives []string
}

// Error implements error.
func (e *CommandNotFoundError) Error() string { return e.Message }

// PanicError is the error reported when a command panics. The application
// recovers the panic, renders it as an error and exits with status 1.
type PanicError struct {
	// Value is the value passed to panic.
	Value any
	// Stack is the stack trace captured where the panic was recovered.
	Stack []byte
}

// Error implements error.
func (e *PanicError) Error() string { return fmt.Sprintf("panic: %v", e.Value) }

// Unwrap returns the panic value when it is itself an error.
func (e *PanicError) Unwrap() error {
	if err, ok := e.Value.(error); ok {
		return err
	}
	return nil
}
