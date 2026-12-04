package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// Wide symbols outside the CJK and emoji blocks (East Asian Width "W") take
// two columns: counting them as one shifts every table border and block
// background that follows them.
func TestWidthOfWideSymbols(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"✅", 2}, // U+2705
		{"❌", 2}, // U+274C
		{"⭐", 2}, // U+2B50
		{"⚡", 2}, // U+26A1
		{"✨", 2}, // U+2728
		{"⏳", 2}, // U+23F3
		{"☕", 2}, // U+2615
		{"🟢", 2}, // U+1F7E2
		{"🈯", 2}, // U+1F22F
		// Their narrow neighbours must stay narrow.
		{"✔", 1}, // U+2714
		{"✓", 1}, // U+2713
		{"✘", 1}, // U+2718
		{"⚠", 1}, // U+26A0, text presentation
		{"→", 1},
		{"─", 1},
		{"★", 1}, // U+2605
	}
	for _, tt := range tests {
		if got := Width(tt.in); got != tt.want {
			t.Errorf("Width(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestStyleTableAlignsWideSymbols(t *testing.T) {
	var buf bytes.Buffer
	NewStyle(nil, NewOutput(&buf, nil, false)).Table(
		[]string{"Check", "OK"},
		[][]string{{"database", "✅"}, {"cache", "no"}},
	)
	want := " ---------- ---- \n" +
		"  Check      OK  \n" +
		" ---------- ---- \n" +
		"  database   ✅  \n" +
		"  cache      no  \n" +
		" ---------- ---- \n\n"
	if got := buf.String(); got != want {
		t.Errorf("table:\n%s\nwant:\n%s", got, want)
	}
}

// A header cell ending with a backslash must not escape the closing tag of
// the header style that is appended right after it.
func TestStyleTableHeaderEndingWithBackslash(t *testing.T) {
	for _, decorated := range []bool{false, true} {
		var buf bytes.Buffer
		NewStyle(nil, NewOutput(&buf, nil, decorated)).Table(
			[]string{`App\`, "Name"},
			[][]string{{"a", "b"}},
		)
		header := `  App\   Name  `
		if decorated {
			header = "  \x1b[32mApp\\\x1b[39m   \x1b[32mName\x1b[39m  "
		}
		want := " ------ ------ \n" +
			header + "\n" +
			" ------ ------ \n" +
			"  a      b     \n" +
			" ------ ------ \n\n"
		if got := buf.String(); got != want {
			t.Errorf("decorated=%v table:\n%q\nwant:\n%q", decorated, got, want)
		}
	}

	var buf bytes.Buffer
	NewStyle(nil, NewOutput(&buf, nil, false)).DefinitionList([2]string{`Dir\`, "x"})
	want := " ------ --- \n" +
		`  Dir\   x  ` + "\n" +
		" ------ --- \n\n"
	if got := buf.String(); got != want {
		t.Errorf("definition list:\n%q\nwant:\n%q", got, want)
	}
}

// The lines of one Writeln call (a table, a block, a rendered error) must
// stay together when several goroutines share the output, e.g. a worker and
// an HTTP server logging to the same console.
func TestOutputWritelnIsNotInterleaved(t *testing.T) {
	var buf bytes.Buffer
	out := NewOutput(&buf, &buf, false)
	const goroutines, calls = 4, 2000
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			for i := 0; i < calls; i++ {
				if i%2 == 0 {
					out.Writeln(name+"1", name+"2", name+"3")
				} else {
					out.ErrorOutput().WritelnAt(VerbosityQuiet, name+"1", name+"2", name+"3")
				}
			}
		}(string(rune('A' + g)))
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != goroutines*calls*3 {
		t.Fatalf("got %d lines, want %d", len(lines), goroutines*calls*3)
	}
	broken := 0
	for i := 0; i < len(lines); i += 3 {
		name := lines[i][:1]
		if lines[i] != name+"1" || lines[i+1] != name+"2" || lines[i+2] != name+"3" {
			broken++
		}
	}
	if broken > 0 {
		t.Errorf("%d of %d Writeln calls were interleaved with another goroutine", broken, len(lines)/3)
	}
}

// A global flag combined with a command's own short flag must behave the
// same whatever their order: "-fh" is "-hf", i.e. --force --help.
func TestGlobalFlagAfterCommandFlagInShortCluster(t *testing.T) {
	type state struct {
		ran         bool
		force       bool
		limit       string
		interactive bool
		verbosity   Verbosity
	}
	newApp := func(got *state) (*Application, Command) {
		cmd := NewCommand("app:purge", "Purges everything", func(_ context.Context, in *Input, out *Output) error {
			*got = state{true, in.OptionBool("force"), in.Option("limit"), in.IsInteractive(), out.Verbosity()}
			return nil
		}).
			AddOption("force", "f", ValueNone, "Do not ask").
			AddOption("limit", "l", ValueRequired, "Limit")
		app := NewApplication("My App", "1.2.3")
		app.Add(cmd)
		return app, cmd
	}

	tests := []struct {
		args       []string
		want       state
		wantStdout string // substring, "" for nothing
	}{
		{[]string{"-fh"}, state{}, "Usage:\n  app:purge [options]"},
		{[]string{"-hf"}, state{}, "Usage:\n  app:purge [options]"},
		{[]string{"-fn"}, state{ran: true, force: true, interactive: false}, ""},
		{[]string{"-nf"}, state{ran: true, force: true, interactive: false}, ""},
		{[]string{"-fq"}, state{ran: true, force: true, interactive: false, verbosity: VerbosityQuiet}, ""},
		{[]string{"-fv"}, state{ran: true, force: true, interactive: true, verbosity: VerbosityVerbose}, ""},
		{[]string{"-fvvv"}, state{ran: true, force: true, interactive: true, verbosity: VerbosityDebug}, ""},
		{[]string{"-vfv"}, state{ran: true, force: true, interactive: true, verbosity: VerbosityVeryVerbose}, ""},
		// The rest of the token is the value of -l: no flag is to be seen there.
		{[]string{"-lh"}, state{ran: true, limit: "h", interactive: true}, ""},
		{[]string{"-flq"}, state{ran: true, force: true, limit: "q", interactive: true}, ""},
		{[]string{"-fl", "n"}, state{ran: true, force: true, limit: "n", interactive: true}, ""},
		// After "--" nothing is a flag.
		{[]string{"-f", "--", "-fh"}, state{}, ""},
	}
	for _, tt := range tests {
		for _, through := range []string{"application", "command tester"} {
			var got state
			app, cmd := newApp(&got)
			var code int
			var stdout string
			if through == "application" {
				tester := NewApplicationTester(app).SetInteractive(true)
				code = tester.Run(context.Background(), append([]string{"app:purge"}, tt.args...)...)
				stdout = tester.Display()
			} else {
				tester := NewCommandTester(cmd).SetInteractive(true)
				code = tester.Execute(context.Background(), tt.args...)
				stdout = tester.Display()
			}
			wantCode := 0
			if len(tt.args) == 3 { // "-f -- -fh": an unexpected argument
				wantCode = 1
			}
			if code != wantCode || got != tt.want {
				t.Errorf("%s %q: code=%d state=%+v, want code=%d state=%+v", through, tt.args, code, got, wantCode, tt.want)
			}
			if (tt.wantStdout == "") != (stdout == "") || !strings.Contains(stdout, tt.wantStdout) {
				t.Errorf("%s %q: stdout = %q, want it to contain %q", through, tt.args, stdout, tt.wantStdout)
			}
		}
	}

	// --version follows the same rule.
	var got state
	app, _ := newApp(&got)
	tester := NewApplicationTester(app)
	if code := tester.Run(context.Background(), "app:purge", "-fV"); code != 0 || got.ran || tester.Display() != "My App 1.2.3\n" {
		t.Errorf("-fV: code=%d ran=%v stdout=%q", code, got.ran, tester.Display())
	}
}

// A hyperlink ends with the string terminator ESC + "\". Unescaping the
// rendered output as a whole turned that backslash and a literal "<" or ">"
// right after the link into "\<", dropping the backslash: the terminal then
// never sees the end of the link sequence and swallows the text that follows.
func TestFormatterHyperlinkFollowedByAngleBracket(t *testing.T) {
	f := NewFormatter(true)
	tests := []struct{ in, want string }{
		{"<href=https://x>link</><World>", "\x1b]8;;https://x\x1b\\link\x1b]8;;\x1b\\<World>"},
		{"<href=https://x>link</>> b", "\x1b]8;;https://x\x1b\\link\x1b]8;;\x1b\\> b"},
		{`<href=https://x>link</>\<info>`, "\x1b]8;;https://x\x1b\\link\x1b]8;;\x1b\\<info>"},
		{`<href=https://x>\<b\></>`, "\x1b]8;;https://x\x1b\\<b>\x1b]8;;\x1b\\"},
	}
	for _, tt := range tests {
		if got := f.Format(tt.in); got != tt.want {
			t.Errorf("Format(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// promptWatcher is an output stream that tells when a question prompt has
// been written.
type promptWatcher struct {
	once     sync.Once
	prompted chan struct{}
}

func (w *promptWatcher) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(" > ")) {
		w.once.Do(func() { close(w.prompted) })
	}
	return len(p), nil
}

// A caller that turns SIGINT into a cancellation (signal.NotifyContext)
// disables the default "Ctrl-C kills the process": a pending question must
// end with the context instead of waiting for Enter and then answering with
// its default.
func TestQuestionEndsWithTheRunContext(t *testing.T) {
	app := NewApplication("", "")
	app.Add(NewCommand("ask", "", func(_ context.Context, in *Input, out *Output) error {
		_, err := NewStyle(in, out).Confirm("Continue?", true)
		return err
	}))

	stdin, keyboard := io.Pipe() // a terminal nobody types on
	defer keyboard.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdout := &promptWatcher{prompted: make(chan struct{})}
	interactive := true

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := app.run(ctx, []string{"ask"}, stdin, stdout, io.Discard, runOptions{interactive: &interactive})
		done <- result{code, err}
	}()

	select {
	case <-stdout.prompted:
	case <-time.After(5 * time.Second):
		t.Fatal("the question was never asked")
	}
	cancel() // Ctrl-C

	select {
	case got := <-done:
		if got.code != ExitFailure || !errors.Is(got.err, context.Canceled) {
			t.Errorf("code=%d err=%v, want status 1 and context.Canceled", got.code, got.err)
		}
	case <-time.After(2 * time.Second):
		keyboard.Close() // let the command end
		<-done
		t.Fatal("the question is still waiting for an answer after the context was cancelled")
	}

	// Once the run is cancelled no question blocks any more.
	in, err := NewInput(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	in.ctx = ctx
	in.SetInteractive(true)
	in.SetStream(stdin)
	if _, err := NewStyle(in, NewOutput(nil, nil, false)).Ask("Name", "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("Ask after cancellation: err=%v, want context.Canceled", err)
	}
}

// Without cancellation the answers are read as before, context or not.
func TestQuestionWithCancellableContextReadsAnswers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewApplication("", "")
	app.Add(NewCommand("ask", "", func(_ context.Context, in *Input, out *Output) error {
		io := NewStyle(in, out)
		first, err := io.Ask("First", "")
		if err != nil {
			return err
		}
		second, err := io.Ask("Second", "")
		if err != nil {
			return err
		}
		_, err = io.Ask("Third", "")
		out.Writeln("got " + first + "+" + second)
		return err
	}))
	tester := NewApplicationTester(app).SetInputs("a", "b")
	code := tester.Run(ctx, "ask")
	if code != ExitFailure || !errors.Is(tester.Err(), ErrMissingInput) || !strings.Contains(tester.Display(), "got a+b\n") {
		t.Errorf("code=%d err=%v stdout=%q", code, tester.Err(), tester.Display())
	}
}
