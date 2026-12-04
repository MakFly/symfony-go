package console

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// newTestStyle returns a style writing to a buffer. A nil answers slice gives
// a non-interactive input.
func newTestStyle(t *testing.T, decorated bool, answers []string) (*Style, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	out := NewOutput(&buf, nil, decorated)
	in, err := NewInput(NewDefinition(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if answers != nil {
		in.SetInteractive(true)
		stdin := ""
		if len(answers) > 0 {
			stdin = strings.Join(answers, "\n") + "\n"
		}
		in.SetStream(strings.NewReader(stdin))
	}
	return NewStyle(in, out), &buf
}

func TestStyleBlocks(t *testing.T) {
	tests := []struct {
		name string
		run  func(s *Style)
		want string
	}{
		{"success", func(s *Style) { s.Success("Done") }, "\n" + pad(" [OK] Done") + "\n\n"},
		{"error", func(s *Style) { s.Error("Broken") }, "\n" + pad(" [ERROR] Broken") + "\n\n"},
		{"warning", func(s *Style) { s.Warning("Careful") }, "\n" + pad(" [WARNING] Careful") + "\n\n"},
		{"note", func(s *Style) { s.Note("FYI") }, "\n" + pad(" ! [NOTE] FYI") + "\n\n"},
		{"info", func(s *Style) { s.Info("FYI") }, "\n" + pad(" [INFO] FYI") + "\n\n"},
		{"caution", func(s *Style) { s.Caution("Danger") }, "\n" + pad(" ! [CAUTION] Danger") + "\n\n"},
		{"comment", func(s *Style) { s.Comment("A <info>styled</info> comment") }, "\n" + pad(" // A styled comment") + "\n\n"},
		{
			"several messages are separated by an empty line",
			func(s *Style) { s.Success("One", "Two") },
			"\n" + pad(" [OK] One") + "\n" + pad("      ") + "\n" + pad("      Two") + "\n\n",
		},
		{
			"multi-line message is indented",
			func(s *Style) { s.Error("One\nTwo") },
			"\n" + pad(" [ERROR] One") + "\n" + pad("         Two") + "\n\n",
		},
		{
			"messages are escaped",
			func(s *Style) { s.Success("Created <john@example.com>") },
			"\n" + pad(" [OK] Created <john@example.com>") + "\n\n",
		},
		{
			"tags in block messages are printed literally",
			func(s *Style) { s.Warning("<info>not styled</info>") },
			"\n" + pad(" [WARNING] <info>not styled</info>") + "\n\n",
		},
		{"no message", func(s *Style) { s.Success() }, "\n\n"},
		{
			"unicode is padded by width, not bytes",
			func(s *Style) { s.Success("Créé ✓") },
			"\n" + pad(" [OK] Créé ✓") + "\n\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, buf := newTestStyle(t, false, nil)
			tt.run(s)
			if buf.String() != tt.want {
				t.Errorf("output\n got %q\nwant %q", buf.String(), tt.want)
			}
		})
	}
}

func TestStyleBlockWrapsLongMessages(t *testing.T) {
	s, buf := newTestStyle(t, false, nil)
	s.Output().SetWidth(30)
	s.Success("The quick brown fox jumps over the lazy dog")

	want := "\n" +
		" [OK] The quick brown fox     \n" +
		"      jumps over the lazy dog \n" +
		"\n"
	if buf.String() != want {
		t.Errorf("output\n got %q\nwant %q", buf.String(), want)
	}
	for _, line := range strings.Split(strings.Trim(buf.String(), "\n"), "\n") {
		if Width(line) != 30 {
			t.Errorf("line %q is %d columns wide, want 30", line, Width(line))
		}
	}
}

func TestStyleBlockWidthIsCappedAt120(t *testing.T) {
	s, buf := newTestStyle(t, false, nil)
	s.Output().SetWidth(200)
	s.Success("Done")
	if line := strings.Split(buf.String(), "\n")[1]; Width(line) != 120 {
		t.Errorf("block line is %d columns wide, want 120", Width(line))
	}
}

func TestStyleDecoratedBlockIsPadded(t *testing.T) {
	s, buf := newTestStyle(t, true, nil)
	s.Success("Done")

	blank := "\x1b[30;42m" + strings.Repeat(" ", 120) + "\x1b[39;49m"
	want := "\n" + blank + "\n" + "\x1b[30;42m" + pad(" [OK] Done") + "\x1b[39;49m" + "\n" + blank + "\n\n"
	if buf.String() != want {
		t.Errorf("output\n got %q\nwant %q", buf.String(), want)
	}
}

func TestStyleTitleAndSection(t *testing.T) {
	s, buf := newTestStyle(t, false, nil)
	s.Title("Liste des éléments")
	s.Section("Part <info>1</info>")
	want := "\n" +
		"Liste des éléments\n" +
		"==================\n" +
		"\n" +
		"Part 1\n" +
		"------\n" +
		"\n"
	if buf.String() != want {
		t.Errorf("output\n got %q\nwant %q", buf.String(), want)
	}

	s, buf = newTestStyle(t, true, nil)
	s.Title("Hi")
	if want := "\n\x1b[33mHi\x1b[39m\n\x1b[33m==\x1b[39m\n\n"; buf.String() != want {
		t.Errorf("decorated title\n got %q\nwant %q", buf.String(), want)
	}
}

func TestStyleTextListingAndBlankLines(t *testing.T) {
	s, buf := newTestStyle(t, false, nil)
	s.Text("one", "<comment>two</comment>")
	s.Write("partial")
	s.Text("three") // must start on its own line
	s.Listing("a", "b")
	s.Writeln("raw")
	s.NewLine()
	s.NewLine(2)
	s.NewLine(0)
	s.NewLine(-1)
	s.Success("ok") // one empty line already precedes it
	s.Text("after")
	s.Section("Next") // text is followed by exactly one empty line

	want := " one\n two\n" +
		"partial\n three\n" +
		" * a\n * b\n\n" +
		"raw\n" +
		"\n\n\n" +
		pad(" [OK] ok") + "\n\n" +
		" after\n" +
		"\n" +
		"Next\n----\n\n"
	if buf.String() != want {
		t.Errorf("output\n got %q\nwant %q", buf.String(), want)
	}
}

func TestStyleTable(t *testing.T) {
	tests := []struct {
		name    string
		headers []string
		rows    [][]string
		want    string
	}{
		{
			"basic",
			[]string{"Name", "Email"},
			[][]string{{"John", "john@example.com"}, {"Élodie", "e@x.io"}},
			" -------- ------------------ \n" +
				"  Name     Email             \n" +
				" -------- ------------------ \n" +
				"  John     john@example.com  \n" +
				"  Élodie   e@x.io            \n" +
				" -------- ------------------ \n\n",
		},
		{
			"tags do not count in widths",
			[]string{"Status"},
			[][]string{{"<info>OK</info>"}, {"<fg=red;options=bold>FAILED</>"}},
			" -------- \n" +
				"  Status  \n" +
				" -------- \n" +
				"  OK      \n" +
				"  FAILED  \n" +
				" -------- \n\n",
		},
		{
			"wide characters",
			[]string{"Lang", "Hello"},
			[][]string{{"ja", "日本語"}, {"fr", "héé"}},
			" ------ -------- \n" +
				"  Lang   Hello   \n" +
				" ------ -------- \n" +
				"  ja     日本語  \n" +
				"  fr     héé     \n" +
				" ------ -------- \n\n",
		},
		{
			"ragged rows",
			[]string{"A", "B"},
			[][]string{{"1"}, {"1", "2", "3"}, {}},
			" --- --- --- \n" +
				"  A   B      \n" +
				" --- --- --- \n" +
				"  1          \n" +
				"  1   2   3  \n" +
				"             \n" +
				" --- --- --- \n\n",
		},
		{
			"multi-line cells",
			[]string{"K", "V"},
			[][]string{{"a", "one\ntwo"}, {"b", "x"}},
			" --- ----- \n" +
				"  K   V    \n" +
				" --- ----- \n" +
				"  a   one  \n" +
				"      two  \n" +
				"  b   x    \n" +
				" --- ----- \n\n",
		},
		{
			"headers only",
			[]string{"A", "B"},
			nil,
			" --- --- \n" +
				"  A   B  \n" +
				" --- --- \n\n",
		},
		{
			"rows only",
			nil,
			[][]string{{"a", "b"}},
			" --- --- \n" +
				"  a   b  \n" +
				" --- --- \n\n",
		},
		{
			"escaped cell",
			[]string{"Tag"},
			[][]string{{Escape("<info>")}},
			" -------- \n" +
				"  Tag     \n" +
				" -------- \n" +
				"  <info>  \n" +
				" -------- \n\n",
		},
		{"empty", nil, nil, "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, buf := newTestStyle(t, false, nil)
			s.Table(tt.headers, tt.rows)
			if buf.String() != tt.want {
				t.Errorf("table\n got:\n%s\nwant:\n%s", buf.String(), tt.want)
			}
		})
	}
}

func TestStyleTableDecoratedHeaders(t *testing.T) {
	s, buf := newTestStyle(t, true, nil)
	s.Table([]string{"A"}, [][]string{{"long"}})
	want := " ------ \n" +
		"  \x1b[32mA\x1b[39m     \n" +
		" ------ \n" +
		"  long  \n" +
		" ------ \n\n"
	if buf.String() != want {
		t.Errorf("table\n got %q\nwant %q", buf.String(), want)
	}
}

func TestStyleHorizontalTableAndDefinitionList(t *testing.T) {
	s, buf := newTestStyle(t, false, nil)
	s.HorizontalTable([]string{"Name", "Age"}, [][]string{{"John", "30"}, {"Jane"}})
	want := " ------ ------ ------ \n" +
		"  Name   John   Jane  \n" +
		"  Age    30           \n" +
		" ------ ------ ------ \n\n"
	if buf.String() != want {
		t.Errorf("horizontal table\n got:\n%s\nwant:\n%s", buf.String(), want)
	}

	s, buf = newTestStyle(t, false, nil)
	s.DefinitionList([2]string{"Version", "1.0"}, [2]string{"Env", "prod"})
	want = " --------- ------ \n" +
		"  Version   1.0   \n" +
		"  Env       prod  \n" +
		" --------- ------ \n\n"
	if buf.String() != want {
		t.Errorf("definition list\n got:\n%s\nwant:\n%s", buf.String(), want)
	}

	s, buf = newTestStyle(t, false, nil)
	s.DefinitionList()
	if buf.String() != "\n" {
		t.Errorf("empty definition list = %q", buf.String())
	}
}

func TestStyleAsk(t *testing.T) {
	tests := []struct {
		name         string
		answers      []string
		defaultValue string
		want         string
		wantDisplay  string
	}{
		{"answer", []string{"alice"}, "bob", "alice", "\n Name [bob]:\n > \n"},
		{"answer is trimmed", []string{"  alice \t"}, "bob", "alice", "\n Name [bob]:\n > \n"},
		{"empty answer uses the default", []string{""}, "bob", "bob", "\n Name [bob]:\n > \n"},
		{"blank answer uses the default", []string{"   "}, "bob", "bob", "\n Name [bob]:\n > \n"},
		{"no default", []string{"alice"}, "", "alice", "\n Name:\n > \n"},
		{"empty answer without default", []string{"", "unused"}, "", "", "\n Name:\n > \n"},
		{"default is escaped", []string{""}, "<b>", "<b>", "\n Name [<b>]:\n > \n"},
		{"non-interactive returns the default", nil, "bob", "bob", ""},
		{"non-interactive without default", nil, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, buf := newTestStyle(t, false, tt.answers)
			got, err := s.Ask("Name", tt.defaultValue)
			if err != nil {
				t.Fatalf("Ask error: %v", err)
			}
			if got != tt.want {
				t.Errorf("Ask = %q, want %q", got, tt.want)
			}
			if buf.String() != tt.wantDisplay {
				t.Errorf("display = %q, want %q", buf.String(), tt.wantDisplay)
			}
		})
	}
}

func TestStyleAskMissingInput(t *testing.T) {
	s, _ := newTestStyle(t, false, []string{})
	if _, err := s.Ask("Name", "bob"); !errors.Is(err, ErrMissingInput) {
		t.Errorf("Ask at EOF = %v, want ErrMissingInput", err)
	}
	if _, err := s.Confirm("Sure?", true); !errors.Is(err, ErrMissingInput) {
		t.Errorf("Confirm at EOF = %v, want ErrMissingInput", err)
	}
	if _, err := s.Choice("Pick", []string{"a"}, "a"); !errors.Is(err, ErrMissingInput) {
		t.Errorf("Choice at EOF = %v, want ErrMissingInput", err)
	}
	if _, err := s.AskHidden("Password"); !errors.Is(err, ErrMissingInput) {
		t.Errorf("AskHidden at EOF = %v, want ErrMissingInput", err)
	}

	// A nil input is non-interactive.
	nilStyle := NewStyle(nil, nil)
	if got, err := nilStyle.Ask("Name", "bob"); err != nil || got != "bob" {
		t.Errorf("Ask with a nil input = %q, %v", got, err)
	}
	if nilStyle.Input() != nil || nilStyle.Output() == nil {
		t.Error("NewStyle(nil, nil) must keep the nil input and create an output")
	}

	// A read error is reported as such, not as a missing input.
	s, _ = newTestStyle(t, false, []string{"x"})
	s.Input().SetStream(failingReader{})
	if _, err := s.Ask("Name", ""); err == nil || errors.Is(err, ErrMissingInput) {
		t.Errorf("Ask on a broken stream = %v", err)
	}
}

func TestStyleQuestionsAreFollowedByOneEmptyLine(t *testing.T) {
	s, buf := newTestStyle(t, false, []string{"alice", "y"})
	s.Text("Intro")
	if _, err := s.Ask("Name", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Confirm("Sure?", false); err != nil {
		t.Fatal(err)
	}
	s.Success("Done")

	want := " Intro\n" +
		"\n" +
		" Name:\n" +
		" > \n" +
		" Sure? (yes/no) [no]:\n" +
		" > \n" +
		pad(" [OK] Done") + "\n\n"
	if buf.String() != want {
		t.Errorf("display\n got %q\nwant %q", buf.String(), want)
	}
}

func TestStyleAskValidated(t *testing.T) {
	notEmpty := func(answer string) error {
		if len(answer) < 3 {
			return errors.New("Too short <3")
		}
		return nil
	}

	s, buf := newTestStyle(t, false, []string{"ab", "", "abcd"})
	got, err := s.AskValidated("Name", "", notEmpty)
	if err != nil || got != "abcd" {
		t.Fatalf("AskValidated = %q, %v", got, err)
	}
	want := "\n Name:\n > " + // first attempt
		"\n" + pad(" [ERROR] Too short <3") + "\n\n" +
		" Name:\n > " + // second attempt (empty)
		"\n" + pad(" [ERROR] Too short <3") + "\n\n" +
		" Name:\n > \n"
	if buf.String() != want {
		t.Errorf("display\n got %q\nwant %q", buf.String(), want)
	}

	s, _ = newTestStyle(t, false, []string{"ab"})
	if _, err := s.AskValidated("Name", "", notEmpty); !errors.Is(err, ErrMissingInput) {
		t.Errorf("exhausted answers = %v, want ErrMissingInput", err)
	}

	// Non-interactive: the default is validated, unless it is empty.
	s, _ = newTestStyle(t, false, nil)
	if got, err := s.AskValidated("Name", "valid", notEmpty); err != nil || got != "valid" {
		t.Errorf("valid default = %q, %v", got, err)
	}
	if _, err := s.AskValidated("Name", "no", notEmpty); err == nil || err.Error() != "Too short <3" {
		t.Errorf("invalid default error = %v", err)
	}
	if got, err := s.AskValidated("Name", "", notEmpty); err != nil || got != "" {
		t.Errorf("empty default = %q, %v", got, err)
	}
}

func TestStyleConfirm(t *testing.T) {
	tests := []struct {
		name         string
		answers      []string
		defaultValue bool
		want         bool
		wantDisplay  string
	}{
		{"yes", []string{"yes"}, false, true, "\n Sure? (yes/no) [no]:\n > \n"},
		{"y", []string{"y"}, false, true, "\n Sure? (yes/no) [no]:\n > \n"},
		{"uppercase", []string{"Y"}, false, true, "\n Sure? (yes/no) [no]:\n > \n"},
		{"no", []string{"no"}, true, false, "\n Sure? (yes/no) [yes]:\n > \n"},
		{"anything else is a no", []string{"maybe"}, true, false, "\n Sure? (yes/no) [yes]:\n > \n"},
		{"empty uses default true", []string{""}, true, true, "\n Sure? (yes/no) [yes]:\n > \n"},
		{"empty uses default false", []string{""}, false, false, "\n Sure? (yes/no) [no]:\n > \n"},
		{"non-interactive default true", nil, true, true, ""},
		{"non-interactive default false", nil, false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, buf := newTestStyle(t, false, tt.answers)
			got, err := s.Confirm("Sure?", tt.defaultValue)
			if err != nil {
				t.Fatalf("Confirm error: %v", err)
			}
			if got != tt.want {
				t.Errorf("Confirm = %v, want %v", got, tt.want)
			}
			if buf.String() != tt.wantDisplay {
				t.Errorf("display = %q, want %q", buf.String(), tt.wantDisplay)
			}
		})
	}
}

func TestStyleChoice(t *testing.T) {
	choices := []string{"red", "green", "blue"}
	prompt := "\n Colour [green]:\n  [0] red\n  [1] green\n  [2] blue\n > "
	retry := " Colour [green]:\n  [0] red\n  [1] green\n  [2] blue\n > "

	tests := []struct {
		name        string
		answers     []string
		want        string
		wantDisplay string
	}{
		{"by value", []string{"blue"}, "blue", prompt + "\n"},
		{"by number", []string{"0"}, "red", prompt + "\n"},
		{"empty uses the default", []string{""}, "green", prompt + "\n"},
		{
			"invalid then valid",
			[]string{"purple", "7", "-1", "2"},
			"blue",
			prompt + "\n" + pad(` [ERROR] Value "purple" is invalid`) + "\n\n" +
				retry + "\n" + pad(` [ERROR] Value "7" is invalid`) + "\n\n" +
				retry + "\n" + pad(` [ERROR] Value "-1" is invalid`) + "\n\n" +
				retry + "\n",
		},
		{"non-interactive returns the default", nil, "green", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, buf := newTestStyle(t, false, tt.answers)
			got, err := s.Choice("Colour", choices, "green")
			if err != nil {
				t.Fatalf("Choice error: %v", err)
			}
			if got != tt.want {
				t.Errorf("Choice = %q, want %q", got, tt.want)
			}
			if buf.String() != tt.wantDisplay {
				t.Errorf("display\n got %q\nwant %q", buf.String(), tt.wantDisplay)
			}
		})
	}
}

func TestStyleChoiceEdgeCases(t *testing.T) {
	// A value takes precedence over a number.
	s, _ := newTestStyle(t, false, []string{"1"})
	if got, err := s.Choice("Pick", []string{"1", "0"}, ""); err != nil || got != "1" {
		t.Errorf("value vs number = %q, %v", got, err)
	}

	// Without default, an empty answer is invalid and asked again.
	s, buf := newTestStyle(t, false, []string{"", "a"})
	if got, err := s.Choice("Pick", []string{"a", "b"}, ""); err != nil || got != "a" {
		t.Errorf("no default = %q, %v", got, err)
	}
	if !strings.Contains(buf.String(), `[ERROR] Value "" is invalid`) || strings.Contains(buf.String(), "Pick [") {
		t.Errorf("display = %q", buf.String())
	}

	// Non-interactive: no default gives "", an unknown default is an error.
	s, _ = newTestStyle(t, false, nil)
	if got, err := s.Choice("Pick", []string{"a"}, ""); err != nil || got != "" {
		t.Errorf("non-interactive without default = %q, %v", got, err)
	}
	if _, err := s.Choice("Pick", []string{"a"}, "zzz"); err == nil || err.Error() != `Value "zzz" is invalid` {
		t.Errorf("unknown default error = %v", err)
	}

	// More than ten choices: keys are aligned.
	many := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}
	s, buf = newTestStyle(t, false, []string{"10"})
	if got, err := s.Choice("Pick", many, ""); err != nil || got != "k" {
		t.Errorf("two-digit number = %q, %v", got, err)
	}
	if !strings.Contains(buf.String(), "  [0 ] a\n") || !strings.Contains(buf.String(), "  [10] k\n") {
		t.Errorf("keys are not aligned: %q", buf.String())
	}

	// No choices at all can never be answered.
	s, _ = newTestStyle(t, false, []string{"x"})
	if _, err := s.Choice("Pick", nil, ""); !errors.Is(err, ErrMissingInput) {
		t.Errorf("empty choices = %v, want ErrMissingInput", err)
	}
}

func TestStyleAskHiddenFromAPipe(t *testing.T) {
	s, buf := newTestStyle(t, false, []string{" s3cret "})
	got, err := s.AskHidden("Password")
	if err != nil || got != "s3cret" {
		t.Fatalf("AskHidden = %q, %v", got, err)
	}
	if want := "\n Password:\n > \n"; buf.String() != want {
		t.Errorf("display = %q, want %q", buf.String(), want)
	}

	s, buf = newTestStyle(t, false, nil)
	if got, err := s.AskHidden("Password"); err != nil || got != "" || buf.Len() != 0 {
		t.Errorf("non-interactive AskHidden = %q, %v, display %q", got, err, buf.String())
	}
}

func TestStyleDecoratedQuestion(t *testing.T) {
	s, buf := newTestStyle(t, true, []string{"x"})
	if _, err := s.Ask("Name", "bob"); err != nil {
		t.Fatal(err)
	}
	want := "\n \x1b[32mName\x1b[39m [\x1b[33mbob\x1b[39m]:\n > \n"
	if buf.String() != want {
		t.Errorf("display = %q, want %q", buf.String(), want)
	}
}

func TestStyleQuietOutput(t *testing.T) {
	s, buf := newTestStyle(t, false, []string{"alice"})
	s.Output().SetVerbosity(VerbosityQuiet)
	s.Title("Title")
	s.Success("Done")
	s.Table([]string{"A"}, [][]string{{"1"}})
	got, err := s.Ask("Name", "bob")
	if err != nil || got != "alice" {
		t.Errorf("Ask = %q, %v", got, err)
	}
	if buf.Len() != 0 {
		t.Errorf("quiet output wrote %q", buf.String())
	}
}

func TestStyleErrorStyle(t *testing.T) {
	var stdout, stderr bytes.Buffer
	s := NewStyle(nil, NewOutput(&stdout, &stderr, false))
	s.ErrorStyle().Warning("On stderr")
	if stdout.Len() != 0 || stderr.String() != "\n"+pad(" [WARNING] On stderr")+"\n\n" {
		t.Errorf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}
