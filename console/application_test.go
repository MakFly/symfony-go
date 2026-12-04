package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// newTestApp builds an application covering namespaces, aliases, hidden
// commands and the usual ways a command can end.
func newTestApp() *Application {
	app := NewApplication("My App", "1.2.3")
	app.Add(
		NewCommand("app:create-user", "Creates a new user", func(_ context.Context, in *Input, out *Output) error {
			role := "user"
			if in.OptionBool("admin") {
				role = "admin"
			}
			out.Writeln(fmt.Sprintf("<info>%s</info> created as %s %s", Escape(in.Argument("email")), role, strings.Join(in.OptionArray("group"), "+")))
			return nil
		}).
			AddArgument("email", ArgRequired, "The user email").
			AddOption("admin", "a", ValueNone, "Grant the admin role").
			AddOption("group", "g", ValueRequired|ValueIsArray, "Groups of the user", []string{"staff"}).
			SetHelp("The <info>%command.name%</info> command creates a user."),
		NewCommand("cache:clear", "Clears the cache", noop).SetAliases("cc"),
		NewCommand("debug:router", "Displays current routes", noop),
		NewCommand("debug:container", "Displays services", noop),
		NewCommand("debug:config", "Dumps the configuration", noop),
		NewCommand("doctrine:migrations:migrate", "Runs the migrations", noop),
		NewCommand("app:secret", "A hidden command", func(_ context.Context, _ *Input, out *Output) error {
			out.Writeln("secret ran")
			return nil
		}).SetHidden(true),
		NewCommand("about", "Displays information", func(_ context.Context, _ *Input, out *Output) error {
			out.Writeln("about ran")
			out.WritelnAt(VerbosityVerbose, "verbose line")
			out.WritelnAt(VerbosityVeryVerbose, "very verbose line")
			out.WritelnAt(VerbosityDebug, "debug line")
			return nil
		}),
	)
	return app
}

func runApp(t *testing.T, app *Application, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	tester := NewApplicationTester(app)
	code = tester.Run(context.Background(), args...)
	return code, tester.Display(), tester.ErrorDisplay()
}

const globalOptionsHelp = `  -h, --help            Display help for the given command. When no command is given display help for the list command
  -q, --quiet           Do not output any message
  -V, --version         Display this application version
      --ansi|--no-ansi  Force (or disable --no-ansi) ANSI output
  -n, --no-interaction  Do not ask any interactive question
  -v|vv|vvv, --verbose  Increase the verbosity of messages: 1 for normal output, 2 for more verbose output and 3 for debug
`

const listOutput = `My App 1.2.3

Usage:
  command [options] [arguments]

Options:
` + globalOptionsHelp + `
Available commands:
  about                        Displays information
  help                         Display help for a command
  list                         List commands
 app
  app:create-user              Creates a new user
 cache
  cache:clear                  [cc] Clears the cache
 debug
  debug:config                 Dumps the configuration
  debug:container              Displays services
  debug:router                 Displays current routes
 doctrine
  doctrine:migrations:migrate  Runs the migrations
`

func TestApplicationList(t *testing.T) {
	app := newTestApp()
	for _, args := range [][]string{nil, {"list"}, {"lis"}, {"-n"}, {"list", "-v"}} {
		code, stdout, stderr := runApp(t, app, args...)
		if code != 0 || stderr != "" {
			t.Errorf("%q: code=%d stderr=%q", args, code, stderr)
		}
		if stdout != listOutput {
			t.Errorf("%q: list output\n got:\n%s\nwant:\n%s", args, stdout, listOutput)
		}
	}
	if strings.Contains(listOutput, "app:secret") {
		t.Fatal("the expected list must not contain the hidden command")
	}
}

func TestApplicationListNamespace(t *testing.T) {
	app := newTestApp()
	want := `My App 1.2.3

Usage:
  command [options] [arguments]

Options:
` + globalOptionsHelp + `
Available commands for the "debug" namespace:
  debug:config     Dumps the configuration
  debug:container  Displays services
  debug:router     Displays current routes
`
	for _, namespace := range []string{"debug", "deb"} {
		code, stdout, _ := runApp(t, app, "list", namespace)
		if code != 0 || stdout != want {
			t.Errorf("list %s (code %d)\n got:\n%s\nwant:\n%s", namespace, code, stdout, want)
		}
	}

	code, stdout, _ := runApp(t, app, "list", "doctrine:migrations")
	if code != 0 || !strings.Contains(stdout, `Available commands for the "doctrine:migrations" namespace:`+"\n  doctrine:migrations:migrate  Runs the migrations\n") {
		t.Errorf("nested namespace (code %d):\n%s", code, stdout)
	}

	code, stdout, stderr := runApp(t, app, "list", "nope")
	if code != 1 || stdout != "" || !strings.Contains(stderr, `There are no commands defined in the "nope" namespace.`) {
		t.Errorf("unknown namespace: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, _, stderr = runApp(t, app, "list", "d")
	if code != 1 || !strings.Contains(stderr, `The namespace "d" is ambiguous.`) ||
		!strings.Contains(stderr, "debug") || !strings.Contains(stderr, "doctrine") {
		t.Errorf("ambiguous namespace: code=%d stderr=%q", code, stderr)
	}
}

func TestApplicationListRaw(t *testing.T) {
	code, stdout, _ := runApp(t, newTestApp(), "list", "--raw")
	want := `about                         Displays information
app:create-user               Creates a new user
cache:clear                   Clears the cache
debug:config                  Dumps the configuration
debug:container               Displays services
debug:router                  Displays current routes
doctrine:migrations:migrate   Runs the migrations
help                          Display help for a command
list                          List commands
`
	if code != 0 || stdout != want {
		t.Errorf("list --raw (code %d)\n got:\n%s\nwant:\n%s", code, stdout, want)
	}
}

const createUserHelp = `Description:
  Creates a new user

Usage:
  app:create-user [options] [--] <email>

Arguments:
  email                 The user email

Options:
  -a, --admin           Grant the admin role
  -g, --group=GROUP     Groups of the user [default: ["staff"]] (multiple values allowed)
` + globalOptionsHelp + `
Help:
  The app:create-user command creates a user.
`

func TestApplicationHelp(t *testing.T) {
	app := newTestApp()
	invocations := [][]string{
		{"help", "app:create-user"},
		{"app:create-user", "--help"},
		{"app:create-user", "-h"},
		{"-h", "app:create-user"},
		{"app:create-user", "-vh"},          // combined short flags
		{"app:create-user", "--nope", "-h"}, // help wins over invalid input
		{"app:create-user", "-h", "a", "b"},
		{"help", "app:cr"},
		{"a:c", "-h"},
	}
	for _, args := range invocations {
		code, stdout, stderr := runApp(t, app, args...)
		if code != 0 || stderr != "" {
			t.Errorf("%q: code=%d stderr=%q", args, code, stderr)
		}
		if stdout != createUserHelp {
			t.Errorf("%q: help output\n got:\n%s\nwant:\n%s", args, stdout, createUserHelp)
		}
	}
}

func TestApplicationHelpVariants(t *testing.T) {
	app := newTestApp()

	// "--help" alone describes the default command.
	code, stdout, _ := runApp(t, app, "--help")
	if code != 0 || !strings.HasPrefix(stdout, "Description:\n  List commands\n\nUsage:\n  list [options] [--] [<namespace>]\n") ||
		!strings.Contains(stdout, "      --raw             To output raw command list\n") {
		t.Errorf("--help (code %d):\n%s", code, stdout)
	}

	// "help" alone describes itself, with its argument default.
	code, stdout, _ = runApp(t, app, "help")
	if code != 0 || !strings.Contains(stdout, "Usage:\n  help [<command_name>]\n") ||
		!strings.Contains(stdout, `  command_name          The command name [default: "help"]`+"\n") {
		t.Errorf("help (code %d):\n%s", code, stdout)
	}

	// Aliases are listed as usages; no help section when there is no help.
	code, stdout, _ = runApp(t, app, "help", "cc")
	if code != 0 || !strings.Contains(stdout, "Usage:\n  cache:clear\n  cc\n") || strings.Contains(stdout, "Help:") {
		t.Errorf("help cc (code %d):\n%s", code, stdout)
	}

	code, stdout, stderr := runApp(t, app, "help", "nope")
	if code != 1 || stdout != "" || !strings.Contains(stderr, `Command "nope" is not defined.`) {
		t.Errorf("help nope: code=%d stderr=%q", code, stderr)
	}

	// After "--", -h is an argument, not the help flag.
	code, stdout, stderr = runApp(t, app, "app:create-user", "--", "-h")
	if code != 0 || stdout != "-h created as user staff\n" {
		t.Errorf("-- -h: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestApplicationVersion(t *testing.T) {
	tests := []struct {
		name, version string
		args          []string
		want          string
	}{
		{"My App", "1.2.3", []string{"--version"}, "My App 1.2.3\n"},
		{"My App", "1.2.3", []string{"-V"}, "My App 1.2.3\n"},
		{"My App", "1.2.3", []string{"app:create-user", "-V"}, "My App 1.2.3\n"},
		{"My App", "1.2.3", []string{"-vV"}, "My App 1.2.3\n"},
		{"My App", "", []string{"-V"}, "My App\n"},
		{"", "", []string{"-V"}, "Console Tool\n"},
		{"", "9", []string{"-V"}, "Console Tool\n"},
	}
	for _, tt := range tests {
		app := NewApplication(tt.name, tt.version)
		app.Add(NewCommand("app:create-user", "", noop))
		code, stdout, stderr := runApp(t, app, tt.args...)
		if code != 0 || stdout != tt.want || stderr != "" {
			t.Errorf("%q/%q %q: code=%d stdout=%q stderr=%q", tt.name, tt.version, tt.args, code, stdout, stderr)
		}
		if app.Name() != tt.name || app.Version() != tt.version {
			t.Errorf("Name/Version = %q/%q", app.Name(), app.Version())
		}
	}
	if got := NewApplication("A", "1").LongVersion(); got != "A <info>1</info>" {
		t.Errorf("LongVersion = %q", got)
	}
}

func TestApplicationFind(t *testing.T) {
	app := newTestApp()
	found := []struct{ name, want string }{
		{"debug:router", "debug:router"},
		{"deb:rou", "debug:router"},
		{"d:r", "debug:router"},
		{"debug:r", "debug:router"},
		{"cc", "cache:clear"},
		{"cache:clear", "cache:clear"},
		{"c:c", "cache:clear"},
		{"DEBUG:ROUTER", "debug:router"},
		{"Deb:Rou", "debug:router"},
		{"abo", "about"},
		{"app:secret", "app:secret"}, // hidden, but reachable by its exact name
		{"doc:mig:mig", "doctrine:migrations:migrate"},
		{"d:m:m", "doctrine:migrations:migrate"},
		{"l", "list"},
	}
	for _, tt := range found {
		cmd, def, err := app.Find(tt.name)
		if err != nil {
			t.Errorf("Find(%q) error: %v", tt.name, err)
			continue
		}
		if cmd == nil || def.Name() != tt.want {
			t.Errorf("Find(%q) = %q, want %q", tt.name, def.Name(), tt.want)
		}
	}

	notFound := []struct {
		name         string
		want         string
		alternatives []string
	}{
		{
			"nope",
			`Command "nope" is not defined.`,
			nil,
		},
		{
			"debug:con",
			"Command \"debug:con\" is ambiguous.\nDid you mean one of these?\n" +
				"    debug:config    Dumps the configuration\n" +
				"    debug:container Displays services.",
			[]string{"debug:config", "debug:container"},
		},
		{
			"d:c",
			"Command \"d:c\" is ambiguous.\nDid you mean one of these?\n" +
				"    debug:config    Dumps the configuration\n" +
				"    debug:container Displays services.",
			[]string{"debug:config", "debug:container"},
		},
		{
			"foo:bar",
			`There are no commands defined in the "foo" namespace.`,
			nil,
		},
		{
			"dbug:router",
			"There are no commands defined in the \"dbug\" namespace.\n\nDid you mean this?\n    debug",
			[]string{"debug"},
		},
		{
			"a", // "about" matches, but so does the "app" namespace
			"Command \"a\" is ambiguous.\nDid you mean one of these?\n" +
				"    about           Displays information\n" +
				"    app:create-user Creates a new user.",
			[]string{"about", "app:create-user"},
		},
		{
			"cache:clera",
			"Command \"cache:clera\" is not defined.\n\nDid you mean this?\n    cache:clear",
			[]string{"cache:clear"},
		},
		{
			"debug",
			"Command \"debug\" is not defined.\n\nDid you mean one of these?\n    debug:config\n    debug:container\n    debug:router",
			[]string{"debug:config", "debug:container", "debug:router"},
		},
		{
			"abot",
			"Command \"abot\" is not defined.\n\nDid you mean this?\n    about",
			[]string{"about"},
		},
		{
			"app:sec", // a hidden command is not reachable by abbreviation
			`The command "app:sec" does not exist.`,
			nil,
		},
		{
			"d:x",
			`The namespace "d" is ambiguous.` + "\nDid you mean one of these?\n    debug\n    doctrine\n    doctrine:migrations.",
			[]string{"debug", "doctrine", "doctrine:migrations"},
		},
	}
	for _, tt := range notFound {
		cmd, def, err := app.Find(tt.name)
		if err == nil {
			t.Errorf("Find(%q) = %q, want an error", tt.name, def.Name())
			continue
		}
		if cmd != nil || def != nil {
			t.Errorf("Find(%q) must return nil values with an error", tt.name)
		}
		var notFoundErr *CommandNotFoundError
		if !errors.As(err, &notFoundErr) {
			t.Errorf("Find(%q) error type = %T", tt.name, err)
			continue
		}
		if err.Error() != tt.want {
			t.Errorf("Find(%q) error\n got %q\nwant %q", tt.name, err.Error(), tt.want)
		}
		if !reflect.DeepEqual(notFoundErr.Alternatives, tt.alternatives) {
			t.Errorf("Find(%q) alternatives = %v, want %v", tt.name, notFoundErr.Alternatives, tt.alternatives)
		}
	}
}

func TestApplicationFindDoesNotSuggestHiddenCommands(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("app:secret", "", noop).SetHidden(true), NewCommand("app:public", "", noop))
	_, _, err := app.Find("app:secre")
	if err == nil || strings.Contains(err.Error(), "app:secret") {
		t.Errorf("error = %v", err)
	}
	// The hidden command is not ambiguous with the visible one either.
	if _, def, err := app.Find("app:p"); err != nil || def.Name() != "app:public" {
		t.Errorf("Find(app:p) = %v, %v", def, err)
	}
	if _, def, err := app.Find("a:"); err != nil || def.Name() != "app:public" {
		t.Errorf("Find(a:) = %v, %v", def, err)
	}
}

func TestApplicationFindAliasesOfTheSameCommand(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("cache:clear", "", noop).SetAliases("cache:purge", "cache:prune"))
	for _, name := range []string{"cache:c", "cache:p", "cache:pu"} {
		if _, def, err := app.Find(name); err != nil || def.Name() != "cache:clear" {
			t.Errorf("Find(%q) = %v, %v", name, def, err)
		}
	}
}

func TestApplicationFindReturnsCopies(t *testing.T) {
	app := newTestApp()
	_, def, err := app.Find("about")
	if err != nil {
		t.Fatal(err)
	}
	def.SetName("mutated").AddOption("extra", "", ValueNone, "")
	for _, d := range app.Commands() {
		d.SetHidden(true)
	}
	if _, again, err := app.Find("about"); err != nil || again.Name() != "about" || again.HasOption("extra") || again.Hidden() {
		t.Errorf("the registry was mutated through a returned definition: %v, %v", again, err)
	}
}

func TestApplicationCommands(t *testing.T) {
	app := newTestApp()
	var names []string
	for _, def := range app.Commands() {
		names = append(names, def.Name())
	}
	want := []string{
		"about", "app:create-user", "app:secret", "cache:clear", "debug:config", "debug:container",
		"debug:router", "doctrine:migrations:migrate", "help", "list",
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("Commands() = %v, want %v", names, want)
	}
	if !app.Has("cc") || !app.Has("about") || app.Has("abo") || app.Has("nope") {
		t.Error("Has must only know exact names and aliases")
	}
}

func TestApplicationAddPanics(t *testing.T) {
	tests := []struct {
		name string
		want string
		fn   func(app *Application)
	}{
		{"nil command", "cannot add a nil command", func(app *Application) { app.Add(nil) }},
		{"empty name", "cannot have an empty name", func(app *Application) { app.Add(unnamedCommand{}) }},
		{"duplicate name", `A command named "about" already exists`, func(app *Application) {
			app.Add(NewCommand("about", "", noop))
		}},
		{"name equal to an alias", `A command named "cc" already exists`, func(app *Application) {
			app.Add(NewCommand("cc", "", noop))
		}},
		{"alias equal to a name", `A command named "about" already exists`, func(app *Application) {
			app.Add(NewCommand("new", "", noop).SetAliases("about"))
		}},
		{"option clashing with a global option", `An option named "help" already exists`, func(app *Application) {
			app.Add(NewCommand("new", "", noop).AddOption("help", "", ValueNone, ""))
		}},
		{"shortcut clashing with a global shortcut", `An option with shortcut "v" already exists`, func(app *Application) {
			app.Add(NewCommand("new", "", noop).AddOption("vendor", "v", ValueRequired, ""))
		}},
		{"option clashing with a global negation", `An option named "no-ansi" already exists`, func(app *Application) {
			app.Add(NewCommand("new", "", noop).AddOption("no-ansi", "", ValueNone, ""))
		}},
		{"reserved argument name", `cannot use the reserved argument name "command"`, func(app *Application) {
			app.Add(NewCommand("new", "", noop).AddArgument("command", ArgRequired, ""))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := newTestApp()
			mustPanic(t, tt.want, func() { tt.fn(app) })
		})
	}
}

type unnamedCommand struct{}

func (unnamedCommand) Configure(*Definition)                          {}
func (unnamedCommand) Execute(context.Context, *Input, *Output) error { return nil }

func TestApplicationConfigureIsCalledOnce(t *testing.T) {
	cmd := &countingCommand{}
	app := NewApplication("", "")
	app.Add(cmd)
	for i := 0; i < 3; i++ {
		runApp(t, app, "count")
		runApp(t, app, "help", "count")
		runApp(t, app)
	}
	if cmd.configured != 1 || cmd.executed != 3 {
		t.Errorf("configured %d times, executed %d times; want 1 and 3", cmd.configured, cmd.executed)
	}
}

type countingCommand struct{ configured, executed int }

func (c *countingCommand) Configure(def *Definition) {
	c.configured++
	def.SetName("count")
}

func (c *countingCommand) Execute(context.Context, *Input, *Output) error {
	c.executed++
	return nil
}

func TestApplicationOverrideBuiltins(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("list", "Custom list", func(_ context.Context, _ *Input, out *Output) error {
		out.Writeln("custom list")
		return nil
	}))
	code, stdout, _ := runApp(t, app)
	if code != 0 || stdout != "custom list\n" {
		t.Errorf("code=%d stdout=%q", code, stdout)
	}
	// The replacement is a regular command: it cannot be replaced again.
	mustPanic(t, `A command named "list" already exists`, func() { app.Add(NewCommand("list", "", noop)) })
}

func TestApplicationDefaultCommand(t *testing.T) {
	app := newTestApp()
	app.SetDefaultCommand("about")
	code, stdout, _ := runApp(t, app)
	if code != 0 || stdout != "about ran\n" {
		t.Errorf("default command: code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = runApp(t, app, "-v")
	if code != 0 || stdout != "about ran\nverbose line\n" {
		t.Errorf("default command with -v: code=%d stdout=%q", code, stdout)
	}

	// A default command with a required argument reports it as missing.
	app.SetDefaultCommand("app:create-user")
	code, _, stderr := runApp(t, app)
	if code != 1 || !strings.Contains(stderr, `Not enough arguments (missing: "email").`) {
		t.Errorf("default with required argument: code=%d stderr=%q", code, stderr)
	}

	app.SetDefaultCommand("nope")
	code, _, stderr = runApp(t, app)
	if code != 1 || !strings.Contains(stderr, `Command "nope" is not defined.`) {
		t.Errorf("unknown default command: code=%d stderr=%q", code, stderr)
	}
}

func TestApplicationRunsCommands(t *testing.T) {
	app := newTestApp()
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"app:create-user", "john@example.com"}, "john@example.com created as user staff\n"},
		{[]string{"app:create-user", "john@example.com", "--admin"}, "john@example.com created as admin staff\n"},
		{[]string{"app:create-user", "-a", "john@example.com"}, "john@example.com created as admin staff\n"},
		{[]string{"app:create-user", "john@example.com", "-g", "a", "--group=b", "-gc"}, "john@example.com created as user a+b+c\n"},
		{[]string{"app:create-user", "-an", "john@example.com"}, "john@example.com created as admin staff\n"},
		{[]string{"a:c", "<info>x</info>"}, "<info>x</info> created as user staff\n"},
		{[]string{"-v", "app:create-user", "john@example.com"}, "john@example.com created as user staff\n"},
		{[]string{"--no-ansi", "app:create-user", "--", "--weird"}, "--weird created as user staff\n"},
		{[]string{"--", "app:create-user", "x"}, "x created as user staff\n"},
		{[]string{"app:secret"}, "secret ran\n"},
		{[]string{"cc"}, ""},
	}
	for _, tt := range tests {
		code, stdout, stderr := runApp(t, app, tt.args...)
		if code != 0 || stdout != tt.want || stderr != "" {
			t.Errorf("%q: code=%d stdout=%q stderr=%q", tt.args, code, stdout, stderr)
		}
	}
}

func TestApplicationInputErrors(t *testing.T) {
	app := newTestApp()
	synopsis := "app:create-user [-a|--admin] [-g|--group GROUP] [--] <email>"
	block := func(message string) string {
		line := "  " + message + "  "
		blank := strings.Repeat(" ", len(line))
		return "\n" + blank + "\n" + line + "\n" + blank + "\n\n"
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing argument", []string{"app:create-user"}, block(`Not enough arguments (missing: "email").`) + synopsis + "\n\n"},
		{"unknown option", []string{"app:create-user", "x", "--nope"}, block(`The "--nope" option does not exist.`) + synopsis + "\n\n"},
		{"unknown shortcut", []string{"app:create-user", "x", "-z"}, block(`The "-z" option does not exist.`) + synopsis + "\n\n"},
		{"missing value", []string{"app:create-user", "x", "--group"}, block(`The "--group" option requires a value.`) + synopsis + "\n\n"},
		{"unexpected value", []string{"app:create-user", "x", "--admin=1"}, block(`The "--admin" option does not accept a value.`) + synopsis + "\n\n"},
		{
			"too many arguments", []string{"app:create-user", "x", "y"},
			block(`Too many arguments to "app:create-user" command, expected arguments "email".`) + synopsis + "\n\n",
		},
		{
			"no arguments expected", []string{"about", "x"},
			block(`No arguments expected for "about" command, got "x".`) + "about\n\n",
		},
		{
			"abbreviation is reported with the full synopsis", []string{"a:c"},
			block(`Not enough arguments (missing: "email").`) + synopsis + "\n\n",
		},
		{"unknown command has no synopsis", []string{"nope"}, block(`Command "nope" is not defined.`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tester := NewApplicationTester(app)
			code := tester.Run(context.Background(), tt.args...)
			if code != 1 || tester.StatusCode() != 1 {
				t.Errorf("code = %d, want 1", code)
			}
			if tester.Display() != "" {
				t.Errorf("stdout = %q, want empty", tester.Display())
			}
			if tester.ErrorDisplay() != tt.want {
				t.Errorf("stderr\n got %q\nwant %q", tester.ErrorDisplay(), tt.want)
			}
			if tester.Err() == nil {
				t.Error("Err() must return the error")
			}
		})
	}
}

func TestApplicationErrorBlockIsRectangular(t *testing.T) {
	_, _, stderr := runApp(t, newTestApp(), "debug:con")
	lines := strings.Split(strings.Trim(stderr, "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d lines: %q", len(lines), stderr)
	}
	for _, line := range lines {
		if Width(line) != Width(lines[0]) {
			t.Errorf("line %q is %d columns wide, want %d", line, Width(line), Width(lines[0]))
		}
	}
	if !strings.HasPrefix(lines[1], `  Command "debug:con" is ambiguous.`) || !strings.HasPrefix(lines[3], "      debug:config    Dumps the configuration") {
		t.Errorf("unexpected block: %q", stderr)
	}
}

func TestApplicationDecoratedErrorBlock(t *testing.T) {
	_, _, stderr := runApp(t, newTestApp(), "about", "x", "--ansi")
	const on, off = "\x1b[37;41m", "\x1b[39;49m"
	message := `  No arguments expected for "about" command, got "x".  `
	blank := on + strings.Repeat(" ", len(message)) + off
	want := "\n" + blank + "\n" + on + message + off + "\n" + blank + "\n\n" + "\x1b[32mabout\x1b[39m\n\n"
	if stderr != want {
		t.Errorf("stderr\n got %q\nwant %q", stderr, want)
	}
}

// exitCommands is an application whose commands end in every possible way.
func exitCommands() *Application {
	app := NewApplication("", "")
	fail := func(name string, err error) Command {
		return NewCommand(name, "", func(context.Context, *Input, *Output) error { return err })
	}
	app.Add(
		fail("ok", nil),
		fail("error", errors.New("something <broke>")),
		fail("exit:zero", Exit(0)),
		fail("exit:two", Exit(ExitInvalid)),
		fail("exit:big", Exit(300)),
		fail("exit:negative", Exit(-1)),
		fail("exit:with", ExitWith(4, errors.New("config missing"))),
		fail("exit:with-zero", ExitWith(0, errors.New("not really fine"))),
		fail("exit:with-nil", ExitWith(5, nil)),
		fail("exit:wrapped", fmt.Errorf("while deploying: %w", Exit(7))),
		fail("exit:wrapped-zero", fmt.Errorf("odd: %w", Exit(0))),
		fail("error:empty", errors.New("")),
		fail("error:multiline", errors.New("first line\nsecond, longer line")),
		fail("error:wrapped", fmt.Errorf("saving user: %w", fmt.Errorf("query failed: %w", io.ErrUnexpectedEOF))),
		fail("error:joined", errors.Join(errors.New("first"), errors.New("second"))),
		fail("error:input", NewInputError("The %q role does not exist.", "boss")),
		NewCommand("panic:string", "", func(context.Context, *Input, *Output) error { panic("boom <b>") }),
		NewCommand("panic:error", "", func(context.Context, *Input, *Output) error { panic(io.ErrClosedPipe) }),
		NewCommand("panic:nil-map", "", func(context.Context, *Input, *Output) error {
			var m map[string]int
			m["x"] = 1
			return nil
		}),
	)
	return app
}

func TestApplicationExitCodes(t *testing.T) {
	app := exitCommands()
	tests := []struct {
		command    string
		code       int
		wantStderr string // substring; "" means stderr must be empty
	}{
		{"ok", 0, ""},
		{"error", 1, "something <broke>"},
		{"exit:zero", 0, ""},
		{"exit:two", 2, ""},
		{"exit:big", 255, ""},
		{"exit:negative", 1, ""},
		{"exit:with", 4, "config missing"},
		{"exit:with-zero", 1, "not really fine"},
		{"exit:with-nil", 5, ""},
		{"exit:wrapped", 7, "while deploying: exit status 7"},
		{"exit:wrapped-zero", 1, "odd: exit status 0"},
		{"error:empty", 1, "[*errors.errorString]"},
		{"error:multiline", 1, "  second, longer line  "},
		{"error:wrapped", 1, "saving user: query failed: unexpected EOF"},
		{"error:joined", 1, "  first   \n  second  "},
		{"error:input", 1, "The \"boss\" role does not exist.  \n" + strings.Repeat(" ", 35) + "\n\nerror:input\n"},
		{"panic:string", 1, "panic: boom <b>"},
		{"panic:error", 1, "panic: io: read/write on closed pipe"},
		{"panic:nil-map", 1, "panic: assignment to entry in nil map"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			tester := NewApplicationTester(app)
			code := tester.Run(context.Background(), tt.command)
			if code != tt.code {
				t.Errorf("code = %d, want %d", code, tt.code)
			}
			if tester.Display() != "" {
				t.Errorf("stdout = %q, want empty", tester.Display())
			}
			stderr := tester.ErrorDisplay()
			if tt.wantStderr == "" && stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
			if !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantStderr)
			}
			if strings.Contains(stderr, "goroutine") || strings.Contains(stderr, "Error chain") {
				t.Errorf("details must only be shown with -v: %q", stderr)
			}
			if (tester.Err() == nil) != (tt.command == "ok") {
				t.Errorf("Err() = %v", tester.Err())
			}
		})
	}
}

func TestApplicationErrorTypesAreKept(t *testing.T) {
	app := exitCommands()
	tester := NewApplicationTester(app)

	tester.Run(context.Background(), "error:wrapped")
	if !errors.Is(tester.Err(), io.ErrUnexpectedEOF) {
		t.Errorf("Err() = %v, want it to wrap io.ErrUnexpectedEOF", tester.Err())
	}

	tester.Run(context.Background(), "panic:error")
	var panicErr *PanicError
	if !errors.As(tester.Err(), &panicErr) || panicErr.Value != io.ErrClosedPipe || len(panicErr.Stack) == 0 {
		t.Errorf("Err() = %#v, want a *PanicError with a stack", tester.Err())
	}
	if !errors.Is(tester.Err(), io.ErrClosedPipe) {
		t.Error("a PanicError must unwrap to the error it recovered")
	}

	tester.Run(context.Background(), "panic:string")
	if !errors.As(tester.Err(), &panicErr) || panicErr.Unwrap() != nil {
		t.Errorf("Err() = %#v", tester.Err())
	}

	tester.Run(context.Background(), "exit:with")
	var exitErr *ExitError
	if !errors.As(tester.Err(), &exitErr) || exitErr.Code != 4 || exitErr.Error() != "config missing" {
		t.Errorf("Err() = %#v", tester.Err())
	}
	if got := Exit(3).Error(); got != "exit status 3" {
		t.Errorf("Exit(3).Error() = %q", got)
	}

	tester.Run(context.Background(), "nope")
	var notFound *CommandNotFoundError
	if !errors.As(tester.Err(), &notFound) {
		t.Errorf("Err() = %#v, want *CommandNotFoundError", tester.Err())
	}

	// The application keeps working after a panic.
	if code := tester.Run(context.Background(), "ok"); code != 0 || tester.Err() != nil {
		t.Errorf("run after a panic: code=%d err=%v", code, tester.Err())
	}
}

func TestApplicationVerboseErrors(t *testing.T) {
	app := exitCommands()

	_, _, stderr := runApp(t, app, "error:wrapped", "-v")
	for _, want := range []string{
		"  [*fmt.wrapError]  ",
		"  saving user: query failed: unexpected EOF  ",
		"Error chain:\n" +
			"  *fmt.wrapError: saving user: query failed: unexpected EOF\n" +
			"    *fmt.wrapError: query failed: unexpected EOF\n" +
			"      *errors.errorString: unexpected EOF\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("verbose stderr = %q, want it to contain %q", stderr, want)
		}
	}

	_, _, stderr = runApp(t, app, "error:joined", "-v")
	if !strings.Contains(stderr, "Error chain:\n  *errors.joinError: first\n    *errors.errorString: first\n    *errors.errorString: second\n") {
		t.Errorf("joined errors chain: %q", stderr)
	}

	// A single error has no chain to show.
	_, _, stderr = runApp(t, app, "error", "-v")
	if strings.Contains(stderr, "Error chain") || !strings.Contains(stderr, "[*errors.errorString]") {
		t.Errorf("single error: %q", stderr)
	}

	// The stack trace of a panic is only shown from -v.
	for _, flag := range []string{"-v", "-vv", "-vvv"} {
		_, _, stderr = runApp(t, app, "panic:string", flag)
		if !strings.Contains(stderr, "Stack trace:\n goroutine ") || !strings.Contains(stderr, "application_test.go") {
			t.Errorf("%s: stack trace missing: %q", flag, stderr)
		}
	}

	// An ExitWith error is unwrapped for display.
	_, _, stderr = runApp(t, app, "exit:with", "-v")
	if !strings.Contains(stderr, "[*errors.errorString]") || strings.Contains(stderr, "ExitError") {
		t.Errorf("ExitWith display: %q", stderr)
	}
}

func TestApplicationLongErrorsAreWrapped(t *testing.T) {
	long := strings.Repeat("word ", 60) + strings.Repeat("x", 200)
	app := NewApplication("", "")
	app.Add(NewCommand("fail", "", func(context.Context, *Input, *Output) error { return errors.New(long) }))
	_, _, stderr := runApp(t, app, "fail")
	lines := strings.Split(strings.Trim(stderr, "\n"), "\n")
	if len(lines) < 5 {
		t.Fatalf("the error was not wrapped: %q", stderr)
	}
	for _, line := range lines {
		if Width(line) > testerWidth-1 || Width(line) != Width(lines[0]) {
			t.Errorf("line is %d columns wide (first line: %d, limit %d)", Width(line), Width(lines[0]), testerWidth-1)
		}
	}
	if got := strings.Join(strings.Fields(stderr), ""); got != strings.Join(strings.Fields(long), "") {
		t.Error("wrapping lost part of the message")
	}
}

func TestApplicationVerbosityFlags(t *testing.T) {
	const normal, verbose = "about ran\n", "about ran\nverbose line\n"
	const veryVerbose, debug = verbose + "very verbose line\n", verbose + "very verbose line\ndebug line\n"
	tests := []struct {
		args []string
		env  string // SHELL_VERBOSITY
		want string
	}{
		{[]string{"about"}, "", normal},
		{[]string{"about", "-v"}, "", verbose},
		{[]string{"about", "--verbose"}, "", verbose},
		{[]string{"-v", "about"}, "", verbose},
		{[]string{"about", "-vv"}, "", veryVerbose},
		{[]string{"about", "-v", "-v"}, "", veryVerbose},
		{[]string{"about", "--verbose", "--verbose"}, "", veryVerbose},
		{[]string{"about", "-vvv"}, "", debug},
		{[]string{"about", "-vvvvv"}, "", debug},
		{[]string{"about", "-nvv"}, "", veryVerbose},
		{[]string{"about", "-q"}, "", ""},
		{[]string{"about", "--quiet"}, "", ""},
		{[]string{"about", "-vq"}, "", ""},
		{[]string{"about", "-q", "-vvv"}, "", ""},
		{[]string{"about"}, "-1", ""},
		{[]string{"about"}, "1", verbose},
		{[]string{"about"}, "2", veryVerbose},
		{[]string{"about"}, "3", debug},
		{[]string{"about"}, "junk", normal},
		{[]string{"about", "-v"}, "3", verbose}, // flags win over the environment
		{[]string{"about", "-q"}, "3", ""},
	}
	app := newTestApp()
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		getenv := func(key string) string {
			if key == "SHELL_VERBOSITY" {
				return tt.env
			}
			return ""
		}
		code, err := app.run(context.Background(), tt.args, nil, &stdout, &stderr, runOptions{getenv: getenv})
		if code != 0 || err != nil {
			t.Errorf("%q: code=%d err=%v", tt.args, code, err)
		}
		if stdout.String() != tt.want {
			t.Errorf("%q (SHELL_VERBOSITY=%q): stdout = %q, want %q", tt.args, tt.env, stdout.String(), tt.want)
		}
	}

	// "-v" after "--" is an argument.
	code, _, stderr := runApp(t, app, "about", "--", "-v")
	if code != 1 || !strings.Contains(stderr, `No arguments expected for "about" command, got "-v".`) {
		t.Errorf("-- -v: code=%d stderr=%q", code, stderr)
	}
}

func TestApplicationQuietStillShowsErrors(t *testing.T) {
	app := exitCommands()
	code, stdout, stderr := runApp(t, app, "error", "-q")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "something <broke>") {
		t.Errorf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runApp(t, app, "-q")
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("quiet list: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestApplicationDecorationDetection(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("show", "", func(_ context.Context, _ *Input, out *Output) error {
		out.Writeln(fmt.Sprintf("<info>decorated=%v</info>", out.IsDecorated()))
		return nil
	}))
	const plain, colored = "decorated=false\n", "\x1b[32mdecorated=true\x1b[39m\n"
	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"buffers are not terminals", []string{"show"}, nil, plain},
		{"--ansi", []string{"show", "--ansi"}, nil, colored},
		{"--no-ansi", []string{"show", "--no-ansi"}, nil, plain},
		{"FORCE_COLOR", []string{"show"}, map[string]string{"FORCE_COLOR": "1"}, colored},
		{"FORCE_COLOR=0", []string{"show"}, map[string]string{"FORCE_COLOR": "0"}, plain},
		{"FORCE_COLOR=false", []string{"show"}, map[string]string{"FORCE_COLOR": "FALSE"}, plain},
		{"NO_COLOR", []string{"show"}, map[string]string{"NO_COLOR": "1"}, plain},
		{"NO_COLOR wins over FORCE_COLOR", []string{"show"}, map[string]string{"NO_COLOR": "1", "FORCE_COLOR": "1"}, plain},
		{"--ansi wins over NO_COLOR", []string{"show", "--ansi"}, map[string]string{"NO_COLOR": "1"}, colored},
		{"--no-ansi wins over FORCE_COLOR", []string{"show", "--no-ansi"}, map[string]string{"FORCE_COLOR": "1"}, plain},
		{"--ansi after -- is ignored", []string{"show", "--", "--ansi"}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			getenv := func(key string) string { return tt.env[key] }
			app.run(context.Background(), tt.args, nil, &stdout, &stderr, runOptions{getenv: getenv})
			if stdout.String() != tt.want {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.want)
			}
		})
	}
}

func TestApplicationWidthDetection(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("width", "", func(_ context.Context, _ *Input, out *Output) error {
		out.Writef("%d", out.Width())
		return nil
	}))
	tests := []struct{ columns, want string }{
		{"", "120"},
		{"100", "100"},
		{" 72 ", "72"},
		{"0", "120"},
		{"-5", "120"},
		{"wide", "120"},
	}
	for _, tt := range tests {
		var stdout bytes.Buffer
		getenv := func(key string) string {
			if key == "COLUMNS" {
				return tt.columns
			}
			return ""
		}
		app.run(context.Background(), []string{"width"}, nil, &stdout, io.Discard, runOptions{getenv: getenv})
		if stdout.String() != tt.want {
			t.Errorf("COLUMNS=%q: width = %s, want %s", tt.columns, stdout.String(), tt.want)
		}
	}
}

func TestApplicationRunWithRealStreams(t *testing.T) {
	// Run itself reads the process environment.
	isolateEnv(t)
	app := newTestApp()
	var stdout, stderr bytes.Buffer
	code := app.Run(context.Background(), []string{"app:create-user", "x@y.z", "--no-ansi"}, strings.NewReader("ignored\n"), &stdout, &stderr)
	if code != 0 || stdout.String() != "x@y.z created as user staff\n" || stderr.Len() != 0 {
		t.Errorf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// Nil streams must not panic.
	if code := app.Run(context.Background(), []string{"about"}, nil, nil, nil); code != 0 {
		t.Errorf("nil streams: code = %d", code)
	}
	if code := app.Run(context.Background(), []string{"nope"}, nil, nil, nil); code != 1 {
		t.Errorf("nil streams, unknown command: code = %d", code)
	}
	var nilCtx context.Context
	if code := app.Run(nilCtx, nil, nil, &stdout, &stderr); code != 0 {
		t.Errorf("nil context: code = %d", code)
	}
}

func TestApplicationStdinIsNotInteractiveUnlessTerminal(t *testing.T) {
	isolateEnv(t)
	app := NewApplication("", "")
	app.Add(NewCommand("ask", "", func(_ context.Context, in *Input, out *Output) error {
		answer, err := NewStyle(in, out).Ask("Name", "default")
		if err != nil {
			return err
		}
		out.Writef("interactive=%v answer=%s", in.IsInteractive(), answer)
		return nil
	}))
	var stdout bytes.Buffer
	code := app.Run(context.Background(), []string{"ask", "--no-ansi"}, strings.NewReader("typed\n"), &stdout, io.Discard)
	if code != 0 || stdout.String() != "interactive=false answer=default" {
		t.Errorf("code=%d stdout=%q", code, stdout.String())
	}
}

func TestApplicationInteractivityFlags(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("ask", "", func(_ context.Context, in *Input, out *Output) error {
		answer, err := NewStyle(in, out).Ask("Name", "default")
		if err != nil {
			return err
		}
		out.ErrorOutput().WritelnAt(VerbosityQuiet, fmt.Sprintf("interactive=%v answer=%s", in.IsInteractive(), answer))
		return nil
	}))
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"ask"}, "interactive=true answer=typed\n"},
		{[]string{"ask", "-n"}, "interactive=false answer=default\n"},
		{[]string{"ask", "--no-interaction"}, "interactive=false answer=default\n"},
		{[]string{"-n", "ask"}, "interactive=false answer=default\n"},
		{[]string{"ask", "-vn"}, "interactive=false answer=default\n"},
		{[]string{"ask", "-q"}, "interactive=false answer=default\n"},
		{[]string{"ask", "--", "-n"}, ""}, // "-n" is an unexpected argument here
	}
	for _, tt := range tests {
		tester := NewApplicationTester(app).SetInputs("typed")
		tester.Run(context.Background(), tt.args...)
		if tt.want != "" && tester.ErrorDisplay() != tt.want {
			t.Errorf("%q: stderr = %q, want %q", tt.args, tester.ErrorDisplay(), tt.want)
		}
		if tt.want == "" && tester.StatusCode() != 1 {
			t.Errorf("%q: code = %d, want 1", tt.args, tester.StatusCode())
		}
	}

	// SetInteractive(false) wins over SetInputs.
	tester := NewApplicationTester(app).SetInputs("typed").SetInteractive(false)
	tester.Run(context.Background(), "ask")
	if tester.ErrorDisplay() != "interactive=false answer=default\n" {
		t.Errorf("SetInteractive(false): %q", tester.ErrorDisplay())
	}

	// Interactive without answers: the question aborts.
	tester = NewApplicationTester(app).SetInteractive(true)
	if code := tester.Run(context.Background(), "ask"); code != 1 || !errors.Is(tester.Err(), ErrMissingInput) ||
		!strings.Contains(tester.ErrorDisplay(), "Aborted.") {
		t.Errorf("no answers: code=%d err=%v stderr=%q", code, tester.Err(), tester.ErrorDisplay())
	}
}

func TestApplicationGlobalOptions(t *testing.T) {
	app := NewApplication("", "")
	app.Definition().
		AddOption("env", "e", ValueRequired, "The Environment name.", "dev").
		AddOption("no-debug", "", ValueNone, "Switch off debug mode.")
	app.Add(NewCommand("show", "Shows the environment", func(_ context.Context, in *Input, out *Output) error {
		out.Writef("env=%s debug=%v command=%s arg=%s", in.Option("env"), !in.OptionBool("no-debug"), in.Argument("command"), in.Argument("what"))
		return nil
	}).AddArgument("what", ArgOptional, "", "-"))

	tests := []struct {
		args []string
		want string
	}{
		{[]string{"show"}, "env=dev debug=true command=show arg=-"},
		{[]string{"show", "--env=prod"}, "env=prod debug=true command=show arg=-"},
		{[]string{"--env=prod", "show"}, "env=prod debug=true command=show arg=-"},
		{[]string{"--env", "prod", "show"}, "env=prod debug=true command=show arg=-"},
		{[]string{"-e", "prod", "show"}, "env=prod debug=true command=show arg=-"},
		{[]string{"-eprod", "show"}, "env=prod debug=true command=show arg=-"},
		{[]string{"-ve", "prod", "show", "x"}, "env=prod debug=true command=show arg=x"},
		{[]string{"--no-debug", "-e", "test", "sho", "x"}, "env=test debug=false command=show arg=x"},
		{[]string{"show", "x", "-e", "prod", "--no-debug"}, "env=prod debug=false command=show arg=x"},
		{[]string{"-e", "", "show"}, "env= debug=true command=show arg=-"},
	}
	for _, tt := range tests {
		code, stdout, stderr := runApp(t, app, tt.args...)
		if code != 0 || stdout != tt.want {
			t.Errorf("%q: code=%d stdout=%q stderr=%q", tt.args, code, stdout, stderr)
		}
	}

	// The value of a global option is not mistaken for the command name,
	// but an option without value does not swallow it either.
	code, _, stderr := runApp(t, app, "--env", "--no-debug", "show")
	if code != 1 || !strings.Contains(stderr, `The "--env" option requires a value.`) {
		t.Errorf("missing value: code=%d stderr=%q", code, stderr)
	}

	_, stdout, _ := runApp(t, app)
	if !strings.Contains(stdout, `  -e, --env=ENV         The Environment name. [default: "dev"]`+"\n") ||
		!strings.Contains(stdout, "      --no-debug        Switch off debug mode.\n") {
		t.Errorf("global options missing from the list:\n%s", stdout)
	}
}

func TestApplicationGlobalOptionAddedAfterCommandConflicts(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("show", "", noop).AddOption("env", "", ValueRequired, ""))
	app.Definition().AddOption("env", "e", ValueRequired, "")

	for _, args := range [][]string{{"show"}, {"show", "-h"}, {"help", "show"}} {
		code, _, stderr := runApp(t, app, args...)
		if code != 1 || !strings.Contains(stderr, `The "show" command conflicts with a global option: An option named "env" already exists.`) {
			t.Errorf("%q: code=%d stderr=%q", args, code, stderr)
		}
	}
	// Other commands are unaffected.
	if code, _, stderr := runApp(t, app, "list"); code != 0 {
		t.Errorf("list: code=%d stderr=%q", code, stderr)
	}
}

type lifecycleCommand struct {
	calls         []string
	initializeErr error
	interactErr   error
}

func (c *lifecycleCommand) Configure(def *Definition) {
	def.SetName("lifecycle").AddArgument("name", ArgRequired, "The name")
}

func (c *lifecycleCommand) Initialize(_ context.Context, in *Input, _ *Output) error {
	c.calls = append(c.calls, "initialize")
	return c.initializeErr
}

func (c *lifecycleCommand) Interact(_ context.Context, in *Input, out *Output) error {
	c.calls = append(c.calls, "interact")
	if c.interactErr != nil {
		return c.interactErr
	}
	if in.Argument("name") == "" {
		name, err := NewStyle(in, out).Ask("Name", "")
		if err != nil {
			return err
		}
		in.SetArgument("name", name)
	}
	return nil
}

func (c *lifecycleCommand) Execute(_ context.Context, in *Input, out *Output) error {
	c.calls = append(c.calls, "execute")
	out.Writeln("Hello " + in.Argument("name"))
	return nil
}

func TestApplicationLifecycleHooks(t *testing.T) {
	t.Run("interact fills the missing argument", func(t *testing.T) {
		cmd := &lifecycleCommand{}
		tester := NewCommandTester(cmd).SetInputs("Fabien")
		if code := tester.Execute(context.Background()); code != 0 {
			t.Fatalf("code = %d, stderr = %q", code, tester.ErrorDisplay())
		}
		if !reflect.DeepEqual(cmd.calls, []string{"initialize", "interact", "execute"}) {
			t.Errorf("calls = %v", cmd.calls)
		}
		if !strings.HasSuffix(tester.Display(), "Hello Fabien\n") {
			t.Errorf("display = %q", tester.Display())
		}
	})
	t.Run("interact is skipped when not interactive", func(t *testing.T) {
		cmd := &lifecycleCommand{}
		tester := NewCommandTester(cmd)
		code := tester.Execute(context.Background())
		if code != 1 || !strings.Contains(tester.ErrorDisplay(), `Not enough arguments (missing: "name").`) {
			t.Errorf("code=%d stderr=%q", code, tester.ErrorDisplay())
		}
		if !reflect.DeepEqual(cmd.calls, []string{"initialize"}) {
			t.Errorf("calls = %v", cmd.calls)
		}
	})
	t.Run("initialize error stops the command", func(t *testing.T) {
		cmd := &lifecycleCommand{initializeErr: errors.New("not ready")}
		tester := NewCommandTester(cmd).SetInputs("x")
		code := tester.Execute(context.Background(), "john")
		if code != 1 || !strings.Contains(tester.ErrorDisplay(), "not ready") || !reflect.DeepEqual(cmd.calls, []string{"initialize"}) {
			t.Errorf("code=%d calls=%v stderr=%q", code, cmd.calls, tester.ErrorDisplay())
		}
	})
	t.Run("interact error stops the command", func(t *testing.T) {
		cmd := &lifecycleCommand{interactErr: Exit(9)}
		tester := NewCommandTester(cmd).SetInputs("x")
		code := tester.Execute(context.Background(), "john")
		if code != 9 || tester.ErrorDisplay() != "" || !reflect.DeepEqual(cmd.calls, []string{"initialize", "interact"}) {
			t.Errorf("code=%d calls=%v stderr=%q", code, cmd.calls, tester.ErrorDisplay())
		}
	})
	t.Run("a panic in a hook is recovered", func(t *testing.T) {
		app := NewApplication("", "")
		app.Add(panickingInitializer{})
		code, _, stderr := runApp(t, app, "boom")
		if code != 1 || !strings.Contains(stderr, "panic: in initialize") {
			t.Errorf("code=%d stderr=%q", code, stderr)
		}
	})
}

type panickingInitializer struct{}

func (panickingInitializer) Configure(def *Definition)                      { def.SetName("boom") }
func (panickingInitializer) Execute(context.Context, *Input, *Output) error { return nil }
func (panickingInitializer) Initialize(context.Context, *Input, *Output) error {
	panic("in initialize")
}

func TestApplicationPassesContextThrough(t *testing.T) {
	isolateEnv(t)
	type key struct{}
	var got context.Context
	app := NewApplication("", "")
	app.Add(NewCommand("ctx", "", func(ctx context.Context, _ *Input, _ *Output) error {
		got = ctx
		return ctx.Err()
	}))

	ctx := context.WithValue(context.Background(), key{}, "value")
	if code := app.Run(ctx, []string{"ctx"}, nil, io.Discard, io.Discard); code != 0 || got != ctx {
		t.Errorf("code=%d, the context was not passed untouched", code)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	var stderr bytes.Buffer
	code := app.Run(cancelled, []string{"ctx", "--no-ansi"}, nil, io.Discard, &stderr)
	if code != 1 || got != cancelled || !strings.Contains(stderr.String(), "context canceled") {
		t.Errorf("cancelled context: code=%d stderr=%q", code, stderr.String())
	}
}

func TestApplicationConcurrentRuns(t *testing.T) {
	isolateEnv(t)
	app := newTestApp()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			email := fmt.Sprintf("user%d@example.com", i)
			var stdout, stderr bytes.Buffer
			code := app.Run(context.Background(), []string{"app:create-user", email, "--no-ansi"}, nil, &stdout, &stderr)
			if code != 0 || stdout.String() != email+" created as user staff\n" {
				t.Errorf("run %d: code=%d stdout=%q stderr=%q", i, code, stdout.String(), stderr.String())
			}
			stdout.Reset()
			if code := app.Run(context.Background(), []string{"list", "--no-ansi"}, nil, &stdout, &stderr); code != 0 || stdout.String() != listOutput {
				t.Errorf("run %d: unexpected list output (code %d)", i, code)
			}
			if code := app.Run(context.Background(), []string{"nope"}, nil, io.Discard, io.Discard); code != 1 {
				t.Errorf("run %d: unknown command code = %d", i, code)
			}
			if _, _, err := app.Find("d:r"); err != nil {
				t.Errorf("run %d: Find error: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestCommandNameDetection(t *testing.T) {
	app := NewApplication("", "")
	app.Definition().AddOption("env", "e", ValueRequired, "")
	tests := []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"list"}, "list"},
		{[]string{"-v", "list"}, "list"},
		{[]string{"--env", "prod", "list"}, "list"},
		{[]string{"--env=prod", "list"}, "list"},
		{[]string{"-e", "prod", "list"}, "list"},
		{[]string{"-eprod", "list"}, "list"},
		{[]string{"-ve", "prod", "list"}, "list"},
		{[]string{"-ev", "prod"}, "prod"}, // "v" is the value of -e
		{[]string{"--env", "-v", "list"}, "list"},
		{[]string{"--env"}, ""},
		{[]string{"--unknown", "value", "list"}, "value"},
		{[]string{"-x", "value"}, "value"},
		{[]string{"--", "list"}, "list"},
		{[]string{"-"}, "-"},
		{[]string{"", "list"}, ""},
		{[]string{"-e", "", "list"}, "list"},
		{[]string{"-v", "-q"}, ""},
	}
	for _, tt := range tests {
		if got := app.commandName(tt.args); got != tt.want {
			t.Errorf("commandName(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

func TestLevenshtein(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"abc", "abc", 0},
		{"kitten", "sitting", 3},
		{"router", "rooter", 1},
		{"été", "ete", 2},
	}
	for _, tt := range tests {
		if got := levenshtein(tt.a, tt.b); got != tt.want {
			t.Errorf("levenshtein(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
