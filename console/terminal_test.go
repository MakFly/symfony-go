package console

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTerminalInfoRejectsNonTerminals(t *testing.T) {
	regular, err := os.Create(filepath.Join(t.TempDir(), "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	closed, err := os.Create(filepath.Join(t.TempDir(), "closed.txt"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()

	var nilFile *os.File
	tests := []struct {
		name   string
		stream any
	}{
		{"nil", nil},
		{"nil file", nilFile},
		{"buffer", &bytes.Buffer{}},
		{"regular file", regular},
		{"pipe reader", reader},
		{"pipe writer", writer},
		{"closed file", closed},
	}
	for _, tt := range tests {
		if isTerminal, width := terminalInfo(tt.stream); isTerminal || width != 0 {
			t.Errorf("%s: terminalInfo = %v, %d; want false, 0", tt.name, isTerminal, width)
		}
	}
}

func TestTerminalInfoRejectsDevNull(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd":
	default:
		t.Skip("the window-size query is not available on " + runtime.GOOS)
	}
	// /dev/null is a character device but not a terminal: "cmd < /dev/null"
	// must not be considered interactive.
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip(err)
	}
	defer devNull.Close()
	if isTerminal, _ := terminalInfo(devNull); isTerminal {
		t.Error("/dev/null was detected as a terminal")
	}
}

func TestDetectDecorationAndWidthOnFiles(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if detectDecoration(file, env(nil)) {
		t.Error("a regular file must not be decorated")
	}
	if !detectDecoration(file, env(map[string]string{"FORCE_COLOR": "1"})) {
		t.Error("FORCE_COLOR must force decoration")
	}
	if detectDecoration(file, env(map[string]string{"FORCE_COLOR": "1", "NO_COLOR": "1"})) {
		t.Error("NO_COLOR must win over FORCE_COLOR")
	}
	if detectDecoration(file, env(map[string]string{"TERM": "dumb"})) {
		t.Error("TERM=dumb must not be decorated")
	}
	if !detectDecoration(file, env(map[string]string{"TERM": "dumb", "FORCE_COLOR": "true"})) {
		t.Error("FORCE_COLOR must win over TERM=dumb")
	}
	if got := detectWidth(file, env(nil)); got != defaultWidth {
		t.Errorf("width of a file = %d, want %d", got, defaultWidth)
	}
	if got := detectWidth(file, env(map[string]string{"COLUMNS": "90"})); got != 90 {
		t.Errorf("width with COLUMNS = %d, want 90", got)
	}
}

func TestOutputStreamsAreDecoratedIndependently(t *testing.T) {
	var stdout, stderr bytes.Buffer
	out := NewOutput(&stdout, &stderr, false)

	// stdout redirected to a file, stderr still on the terminal.
	out.setDecoration(false, true)
	if out.IsDecorated() || !out.ErrorOutput().IsDecorated() {
		t.Fatal("streams must keep their own decoration")
	}
	out.Writeln("<info>plain</info>")
	out.ErrorOutput().Writeln("<info>coloured</info>")
	if stdout.String() != "plain\n" || stderr.String() != "\x1b[32mcoloured\x1b[39m\n" {
		t.Errorf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}

	// Blocks are padded with empty lines on the decorated stream only.
	stdout.Reset()
	stderr.Reset()
	style := NewStyle(nil, out)
	style.Success("ok")
	style.ErrorStyle().Success("ok")
	if got := bytes.Count(stdout.Bytes(), []byte("\n")); got != 3 {
		t.Errorf("undecorated block has %d lines, want 3", got)
	}
	if got := bytes.Count(stderr.Bytes(), []byte("\n")); got != 5 {
		t.Errorf("decorated block has %d lines, want 5", got)
	}

	// An explicit SetDecorated applies to both, from either side.
	out.ErrorOutput().SetDecorated(true)
	if !out.IsDecorated() || !out.ErrorOutput().IsDecorated() || !out.Formatter().IsDecorated() {
		t.Error("SetDecorated must apply to both streams")
	}

	single := NewOutput(&stdout, nil, false)
	single.setDecoration(true, false)
	if !single.IsDecorated() {
		t.Error("setDecoration on a single stream must use the stdout value")
	}
}
