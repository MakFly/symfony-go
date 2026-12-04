package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// greetCommand is a struct-based command using most of the public API.
type greetCommand struct{}

func (greetCommand) Configure(def *Definition) {
	def.SetName("app:greet").
		SetDescription("Greets someone").
		AddArgument("name", ArgOptional, "Who to greet").
		AddOption("yell", "y", ValueNone, "Shout the greeting").
		AddOption("times", "t", ValueRequired, "How many times", 1)
}

func (greetCommand) Execute(_ context.Context, in *Input, out *Output) error {
	io := NewStyle(in, out)
	name := in.Argument("name")
	if name == "" {
		var err error
		if name, err = io.Ask("Who do you want to greet?", "World"); err != nil {
			return err
		}
	}
	times, err := in.OptionInt("times")
	if err != nil {
		return err
	}
	if times < 1 {
		return ExitWith(ExitInvalid, fmt.Errorf("--times must be positive, got %d", times))
	}
	greeting := "Hello " + name
	if in.OptionBool("yell") {
		greeting = strings.ToUpper(greeting) + "!"
	}
	for i := 0; i < times; i++ {
		io.Text(Escape(greeting))
	}
	out.ErrorOutput().Writeln("greeted")
	return nil
}

func TestCommandTester(t *testing.T) {
	tests := []struct {
		name        string
		inputs      []string
		args        []string
		code        int
		wantDisplay string
		wantError   string // substring of ErrorDisplay
	}{
		{"argument", nil, []string{"Fabien"}, 0, " Hello Fabien\n", "greeted\n"},
		{"flag", nil, []string{"Fabien", "--yell"}, 0, " HELLO FABIEN!\n", "greeted\n"},
		{"shortcut and value", nil, []string{"-y", "-t", "2", "Fabien"}, 0, " HELLO FABIEN!\n HELLO FABIEN!\n", "greeted\n"},
		{"non-interactive question returns its default", nil, nil, 0, " Hello World\n", "greeted\n"},
		{
			"answer from SetInputs", []string{"Ryan"}, nil, 0,
			"\n Who do you want to greet? [World]:\n > \n Hello Ryan\n", "greeted\n",
		},
		{
			"empty answer", []string{""}, nil, 0,
			"\n Who do you want to greet? [World]:\n > \n Hello World\n", "greeted\n",
		},
		{"-n disables the question", []string{"Ryan"}, []string{"-n"}, 0, " Hello World\n", "greeted\n"},
		{"quiet", nil, []string{"Fabien", "-q"}, 0, "", ""},
		{"escaped output", nil, []string{"<b>"}, 0, " Hello <b>\n", "greeted\n"},
		{"invalid option value", nil, []string{"Fabien", "--times=many"}, 1, "", `The "--times" option expects an integer, got "many".`},
		{"custom exit status", nil, []string{"Fabien", "--times=0"}, 2, "", "--times must be positive, got 0"},
		{"unknown option", nil, []string{"--nope"}, 1, "", `The "--nope" option does not exist.`},
		{"too many arguments", nil, []string{"a", "b"}, 1, "", `Too many arguments, expected arguments "name".`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tester := NewCommandTester(greetCommand{})
			if tt.inputs != nil {
				tester.SetInputs(tt.inputs...)
			}
			code := tester.Execute(context.Background(), tt.args...)
			if code != tt.code || tester.StatusCode() != tt.code {
				t.Errorf("code = %d (StatusCode %d), want %d", code, tester.StatusCode(), tt.code)
			}
			if tester.Display() != tt.wantDisplay {
				t.Errorf("Display() = %q, want %q", tester.Display(), tt.wantDisplay)
			}
			if !strings.Contains(tester.ErrorDisplay(), tt.wantError) || (tt.wantError == "" && tester.ErrorDisplay() != "") {
				t.Errorf("ErrorDisplay() = %q, want it to contain %q", tester.ErrorDisplay(), tt.wantError)
			}
			if (tester.Err() != nil) != (tt.code != 0) {
				t.Errorf("Err() = %v with code %d", tester.Err(), tt.code)
			}
		})
	}
}

func TestCommandTesterInputErrorShowsSynopsis(t *testing.T) {
	tester := NewCommandTester(greetCommand{})
	tester.Execute(context.Background(), "--nope")
	want := "\n" +
		"                                       \n" +
		"  The \"--nope\" option does not exist.  \n" +
		"                                       \n" +
		"\n" +
		"app:greet [-y|--yell] [-t|--times TIMES] [--] [<name>]\n" +
		"\n"
	if tester.ErrorDisplay() != want {
		t.Errorf("ErrorDisplay()\n got %q\nwant %q", tester.ErrorDisplay(), want)
	}
	var inputErr *InputError
	if !errors.As(tester.Err(), &inputErr) {
		t.Errorf("Err() = %T, want *InputError", tester.Err())
	}
}

func TestCommandTesterHelp(t *testing.T) {
	tester := NewCommandTester(greetCommand{})
	code := tester.Execute(context.Background(), "--help")
	if code != 0 || !strings.HasPrefix(tester.Display(), "Description:\n  Greets someone\n\nUsage:\n  app:greet [options] [--] [<name>]\n") ||
		!strings.Contains(tester.Display(), "  -t, --times=TIMES     How many times [default: 1]\n") {
		t.Errorf("code=%d display:\n%s", code, tester.Display())
	}
}

func TestCommandTesterIsReusable(t *testing.T) {
	tester := NewCommandTester(greetCommand{})

	if code := tester.Execute(context.Background(), "--nope"); code != 1 || tester.Err() == nil {
		t.Fatalf("first run: code=%d err=%v", code, tester.Err())
	}
	if code := tester.Execute(context.Background(), "Fabien"); code != 0 {
		t.Fatalf("second run: code=%d", code)
	}
	if tester.Err() != nil || tester.Display() != " Hello Fabien\n" || tester.ErrorDisplay() != "greeted\n" {
		t.Errorf("state leaked between runs: err=%v display=%q stderr=%q", tester.Err(), tester.Display(), tester.ErrorDisplay())
	}

	// Inputs are replayed from the start on each run.
	tester.SetInputs("Ryan")
	for i := 0; i < 2; i++ {
		tester.Execute(context.Background())
		if !strings.HasSuffix(tester.Display(), " Hello Ryan\n") {
			t.Errorf("run %d: display = %q", i, tester.Display())
		}
	}

	// Interactive without any answer left: the question aborts.
	tester.SetInputs()
	if code := tester.Execute(context.Background()); code != 1 || !errors.Is(tester.Err(), ErrMissingInput) {
		t.Errorf("no answers: code=%d err=%v", code, tester.Err())
	}
	tester.SetInteractive(false)
	if code := tester.Execute(context.Background()); code != 0 || tester.Display() != " Hello World\n" {
		t.Errorf("SetInteractive(false): code=%d display=%q", code, tester.Display())
	}
}

func TestCommandTesterIgnoresTheEnvironment(t *testing.T) {
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("SHELL_VERBOSITY", "-1")
	t.Setenv("COLUMNS", "20")

	tester := NewCommandTester(NewCommand("show", "", func(_ context.Context, _ *Input, out *Output) error {
		NewStyle(nil, out).Success("Done")
		return nil
	}))
	tester.Execute(context.Background())
	if want := "\n" + pad(" [OK] Done") + "\n\n"; tester.Display() != want {
		t.Errorf("Display() = %q, want %q", tester.Display(), want)
	}

	// Decoration is opt-in.
	tester.Execute(context.Background(), "--ansi")
	if !strings.Contains(tester.Display(), "\x1b[30;42m [OK] Done") {
		t.Errorf("--ansi display = %q", tester.Display())
	}
}

func TestCommandTesterInvalidCommandPanics(t *testing.T) {
	mustPanic(t, "cannot have an empty name", func() { NewCommandTester(unnamedCommand{}) })
	mustPanic(t, "cannot add a nil command", func() { NewCommandTester(nil) })
}

func TestCommandTesterNilContext(t *testing.T) {
	var ctx context.Context
	tester := NewCommandTester(NewCommand("ctx", "", func(ctx context.Context, _ *Input, _ *Output) error {
		if ctx == nil {
			return errors.New("nil context")
		}
		return nil
	}))
	if code := tester.Execute(ctx); code != 0 {
		t.Errorf("code = %d, stderr = %q", code, tester.ErrorDisplay())
	}
}

func TestApplicationTester(t *testing.T) {
	app := NewApplication("Tested", "1.0")
	app.Add(greetCommand{})
	tester := NewApplicationTester(app).SetInputs("Ryan")

	if code := tester.Run(context.Background(), "app:greet"); code != 0 || !strings.HasSuffix(tester.Display(), " Hello Ryan\n") {
		t.Errorf("code=%d display=%q", code, tester.Display())
	}
	if code := tester.Run(context.Background(), "app:gre", "Fabien", "-y"); code != 0 || tester.Display() != " HELLO FABIEN!\n" {
		t.Errorf("code=%d display=%q", code, tester.Display())
	}
	if code := tester.Run(context.Background(), "nope"); code != 1 || tester.Display() != "" || tester.Err() == nil ||
		!strings.Contains(tester.ErrorDisplay(), `Command "nope" is not defined.`) {
		t.Errorf("code=%d stderr=%q", code, tester.ErrorDisplay())
	}
	if code := tester.Run(context.Background(), "--version"); code != 0 || tester.Display() != "Tested 1.0\n" || tester.Err() != nil {
		t.Errorf("code=%d display=%q", code, tester.Display())
	}
}
