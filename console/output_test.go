package console

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestOutputWrites(t *testing.T) {
	var buf bytes.Buffer
	out := NewOutput(&buf, nil, false)

	out.Write("<info>a</info>")
	out.Writeln("b", "<comment>c</comment>")
	out.Writeln()
	out.Writef("%d-%s\n", 7, "<error>x</error>")
	out.WriteRaw("<info>raw</info>\n")

	want := "ab\nc\n\n7-x\n<info>raw</info>\n"
	if buf.String() != want {
		t.Errorf("output = %q, want %q", buf.String(), want)
	}
	if out.Writer() != &buf {
		t.Error("Writer() must return the raw writer")
	}
}

func TestOutputDecoration(t *testing.T) {
	var buf, errBuf bytes.Buffer
	out := NewOutput(&buf, &errBuf, true)
	if !out.IsDecorated() || !out.ErrorOutput().IsDecorated() {
		t.Fatal("both streams must be decorated")
	}
	out.Write("<info>ok</info>")
	if buf.String() != "\x1b[32mok\x1b[39m" {
		t.Errorf("decorated output = %q", buf.String())
	}

	out.ErrorOutput().SetDecorated(false)
	if out.IsDecorated() {
		t.Error("decoration must be shared with the error output")
	}
	buf.Reset()
	out.Write("<info>ok</info>")
	if buf.String() != "ok" {
		t.Errorf("undecorated output = %q", buf.String())
	}

	if err := out.Formatter().SetStyle("brand", FormatterStyle{Foreground: "magenta"}); err != nil {
		t.Fatal(err)
	}
	out.SetDecorated(true)
	out.ErrorOutput().Write("<brand>x</brand>")
	if errBuf.String() != "\x1b[35mx\x1b[39m" {
		t.Errorf("custom style on the error output = %q", errBuf.String())
	}
}

func TestOutputVerbosity(t *testing.T) {
	levels := []Verbosity{VerbosityQuiet, VerbosityNormal, VerbosityVerbose, VerbosityVeryVerbose, VerbosityDebug}
	if VerbosityQuiet != -1 || VerbosityNormal != 0 || VerbosityDebug != 3 {
		t.Fatalf("verbosity values must match SHELL_VERBOSITY, got %v", levels)
	}
	tests := []struct {
		level                              Verbosity
		quiet, verbose, veryVerbose, debug bool
		want                               string
	}{
		{VerbosityQuiet, true, false, false, false, "Q\n"},
		{VerbosityNormal, false, false, false, false, "Q\nN\nN\n"},
		{VerbosityVerbose, false, true, false, false, "Q\nN\nN\nV\n"},
		{VerbosityVeryVerbose, false, true, true, false, "Q\nN\nN\nV\nVV"},
		{VerbosityDebug, false, true, true, true, "Q\nN\nN\nV\nVVD\n"},
	}
	for _, tt := range tests {
		var buf bytes.Buffer
		out := NewOutput(&buf, nil, false)
		out.SetVerbosity(tt.level)
		if out.Verbosity() != tt.level {
			t.Errorf("Verbosity() = %d, want %d", out.Verbosity(), tt.level)
		}
		if out.IsQuiet() != tt.quiet || out.IsVerbose() != tt.verbose || out.IsVeryVerbose() != tt.veryVerbose || out.IsDebug() != tt.debug {
			t.Errorf("level %d: unexpected Is* flags", tt.level)
		}
		out.WritelnAt(VerbosityQuiet, "Q")
		out.Writeln("N")
		out.WriteRaw("N\n")
		out.WritelnAt(VerbosityVerbose, "V")
		out.WriteAt(VerbosityVeryVerbose, "VV")
		out.WritelnAt(VerbosityDebug, "D")
		if buf.String() != tt.want {
			t.Errorf("level %d: output = %q, want %q", tt.level, buf.String(), tt.want)
		}
	}
}

func TestOutputErrorOutput(t *testing.T) {
	var buf, errBuf bytes.Buffer
	out := NewOutput(&buf, &errBuf, false)
	errOut := out.ErrorOutput()
	if errOut == out || errOut.ErrorOutput() != errOut {
		t.Fatal("ErrorOutput must be a distinct output that is its own error output")
	}

	out.SetVerbosity(VerbosityQuiet)
	if !errOut.IsQuiet() {
		t.Error("verbosity must be shared with the error output")
	}
	out.Writeln("hidden")
	errOut.Writeln("hidden too")
	errOut.WritelnAt(VerbosityQuiet, "<error>shown</error>")
	if buf.Len() != 0 || errBuf.String() != "shown\n" {
		t.Errorf("stdout = %q, stderr = %q", buf.String(), errBuf.String())
	}

	single := NewOutput(&buf, nil, false)
	if single.ErrorOutput() != single {
		t.Error("without an error writer, ErrorOutput must return the output itself")
	}
}

func TestOutputNilWriter(t *testing.T) {
	out := NewOutput(nil, nil, false)
	out.Writeln("discarded") // must not panic
	if out.Writer() == nil {
		t.Error("a nil writer must be replaced by a discarding one")
	}
}

func TestOutputWidth(t *testing.T) {
	out := NewOutput(nil, nil, false)
	if out.Width() != 120 {
		t.Errorf("default width = %d, want 120", out.Width())
	}
	out.SetWidth(80)
	out.SetWidth(0)
	out.SetWidth(-3)
	if out.Width() != 80 || out.ErrorOutput().Width() != 80 {
		t.Errorf("width = %d, want 80", out.Width())
	}
}

// brokenWriter fails every write, like a closed pipe.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestOutputBrokenWriterDoesNotPanic(t *testing.T) {
	out := NewOutput(brokenWriter{}, brokenWriter{}, true)
	out.Writeln("<info>lost</info>")
	out.ErrorOutput().Writeln("lost")
	NewStyle(nil, out).Success("lost")
}

func TestOutputConcurrentWrites(t *testing.T) {
	var buf bytes.Buffer
	out := NewOutput(&buf, &buf, false)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				out.Writeln(fmt.Sprintf("<info>line %d</info>", i))
				out.ErrorOutput().WritelnAt(VerbosityQuiet, "err")
				_ = out.IsVerbose()
				out.SetVerbosity(VerbosityNormal)
			}
		}(i)
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 800 {
		t.Fatalf("got %d lines, want 800", len(lines))
	}
	for _, line := range lines {
		if line != "err" && !strings.HasPrefix(line, "line ") {
			t.Fatalf("interleaved write: %q", line)
		}
	}
}
