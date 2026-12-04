package console

import (
	"bytes"
	"context"
	"io"
	"strings"
)

// testerWidth is the fixed line width used by the testers, so that blocks and
// wrapped errors do not depend on the machine running the tests.
const testerWidth = 120

// tester holds what CommandTester and ApplicationTester have in common.
type tester struct {
	inputs      []string
	hasInputs   bool
	interactive *bool
	stdout      bytes.Buffer
	stderr      bytes.Buffer
	code        int
	err         error
}

func (t *tester) setInputs(lines []string) {
	t.inputs = append([]string(nil), lines...)
	t.hasInputs = true
}

// prepare resets the previous run and returns the stdin reader and run
// options of the next one. The environment is ignored and the output is
// undecorated unless --ansi is passed.
func (t *tester) prepare() (io.Reader, runOptions) {
	t.stdout.Reset()
	t.stderr.Reset()
	t.code, t.err = 0, nil

	interactive := t.hasInputs
	if t.interactive != nil {
		interactive = *t.interactive
	}
	decorated := false
	stdin := ""
	if len(t.inputs) > 0 {
		stdin = strings.Join(t.inputs, "\n") + "\n"
	}
	return strings.NewReader(stdin), runOptions{
		getenv:      func(string) string { return "" },
		interactive: &interactive,
		decorated:   &decorated,
		width:       testerWidth,
	}
}

// CommandTester runs a single command in memory and captures what it prints
// (Symfony: CommandTester).
//
//	tester := console.NewCommandTester(createUser{})
//	code := tester.Execute(ctx, "john@example.com", "--admin")
//	// tester.Display() contains "[OK] Created john@example.com"
//
// The global options (-v, -q, -n, --ansi, ...) are available. The output is
// undecorated and laid out for a 120-column terminal, and the environment is
// ignored. The input is interactive only after SetInputs or
// SetInteractive(true); otherwise questions return their default.
type CommandTester struct {
	tester
	app *Application
	reg *registration
}

// NewCommandTester returns a tester for cmd. It panics like
// [Application.Add] when the command is invalid.
func NewCommandTester(cmd Command) *CommandTester {
	app := NewApplication("", "")
	return &CommandTester{app: app, reg: app.add(cmd, false)}
}

// SetInputs sets the answers given to interactive questions, one per line,
// and makes the input interactive (CommandTester::setInputs()). A question
// asked after the answers are exhausted fails with [ErrMissingInput].
func (t *CommandTester) SetInputs(lines ...string) *CommandTester {
	t.setInputs(lines)
	return t
}

// SetInteractive forces the input to be interactive or not, whatever
// SetInputs says.
func (t *CommandTester) SetInteractive(interactive bool) *CommandTester {
	t.interactive = &interactive
	return t
}

// Execute runs the command with the given arguments and options, without the
// command name, e.g. Execute(ctx, "john@example.com", "--admin"), and returns
// the exit status. Each call starts from empty displays.
func (t *CommandTester) Execute(ctx context.Context, args ...string) int {
	stdin, opts := t.prepare()
	if ctx == nil {
		ctx = context.Background()
	}
	rio := t.app.setupIO(t.reg.def, args, stdin, &t.stdout, &t.stderr, opts)
	if t.app.countFlag(t.reg.def, args, "help") > 0 {
		t.code, t.err = t.app.finish(rio.out, t.app.describeCommand(rio.out, t.reg.def), "")
		return t.code
	}
	t.code, t.err = t.app.runCommand(ctx, t.reg, args, rio, nil)
	return t.code
}

// Display returns what the last execution wrote to the standard output.
func (t *CommandTester) Display() string { return t.stdout.String() }

// ErrorDisplay returns what the last execution wrote to the error output,
// rendered errors included.
func (t *CommandTester) ErrorDisplay() string { return t.stderr.String() }

// Err returns the error that ended the last execution, or nil: the error
// returned by the command, an *[InputError] for invalid input, a
// *[PanicError] if the command panicked.
func (t *CommandTester) Err() error { return t.err }

// StatusCode returns the exit status of the last execution.
func (t *CommandTester) StatusCode() int { return t.code }

// ApplicationTester runs a whole application in memory, command resolution
// included (Symfony: ApplicationTester). It follows the same rules as
// [CommandTester].
type ApplicationTester struct {
	tester
	app *Application
}

// NewApplicationTester returns a tester for app.
func NewApplicationTester(app *Application) *ApplicationTester {
	return &ApplicationTester{app: app}
}

// SetInputs sets the answers given to interactive questions and makes the
// input interactive.
func (t *ApplicationTester) SetInputs(lines ...string) *ApplicationTester {
	t.setInputs(lines)
	return t
}

// SetInteractive forces the input to be interactive or not.
func (t *ApplicationTester) SetInteractive(interactive bool) *ApplicationTester {
	t.interactive = &interactive
	return t
}

// Run runs the application with the given arguments, command name included,
// e.g. Run(ctx, "app:create-user", "john@example.com"), and returns the exit
// status.
func (t *ApplicationTester) Run(ctx context.Context, args ...string) int {
	stdin, opts := t.prepare()
	t.code, t.err = t.app.run(ctx, args, stdin, &t.stdout, &t.stderr, opts)
	return t.code
}

// Display returns what the last run wrote to the standard output.
func (t *ApplicationTester) Display() string { return t.stdout.String() }

// ErrorDisplay returns what the last run wrote to the error output.
func (t *ApplicationTester) ErrorDisplay() string { return t.stderr.String() }

// Err returns the error that ended the last run, or nil.
func (t *ApplicationTester) Err() error { return t.err }

// StatusCode returns the exit status of the last run.
func (t *ApplicationTester) StatusCode() int { return t.code }
