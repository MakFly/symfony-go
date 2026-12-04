package console

import (
	"fmt"
	"io"
	"sync"
)

// Verbosity is the verbosity level of an [Output], as selected by -q, -v,
// -vv and -vvv (Symfony: OutputInterface::VERBOSITY_*). The values match the
// SHELL_VERBOSITY environment variable and the zero value is the normal
// level.
type Verbosity int

const (
	// VerbosityQuiet suppresses everything but errors (-q).
	VerbosityQuiet Verbosity = iota - 1
	// VerbosityNormal is the default level.
	VerbosityNormal
	// VerbosityVerbose shows more detailed messages (-v).
	VerbosityVerbose
	// VerbosityVeryVerbose shows informative non-essential messages (-vv).
	VerbosityVeryVerbose
	// VerbosityDebug shows debug messages (-vvv).
	VerbosityDebug
)

// defaultWidth is the line width assumed when the output is not a terminal.
const defaultWidth = 120

// outputSettings is shared by an Output and its error output so that both
// stay in sync, like Symfony's ConsoleOutput.
type outputSettings struct {
	mu        sync.Mutex
	verbosity Verbosity
	width     int
	formatter *Formatter
	streams   []*Output // the output and, when distinct, its error output
}

// Output writes formatted messages to the standard output and gives access
// to the error output (Symfony: ConsoleOutput). Messages may contain style
// tags, see [Formatter]. An Output is safe for concurrent use.
type Output struct {
	w         io.Writer
	s         *outputSettings
	err       *Output // nil when this is the error output or there is none
	decorated bool    // per stream: only one of the two may be a terminal
	tail      string  // last two bytes written, used by Style to manage blank lines
}

// NewOutput returns an output writing to w, with errW as its error output.
// A nil w discards everything; a nil errW makes ErrorOutput return the output
// itself. decorated selects whether style tags become ANSI escape sequences
// or are stripped.
func NewOutput(w io.Writer, errW io.Writer, decorated bool) *Output {
	if w == nil {
		w = io.Discard
	}
	settings := &outputSettings{width: defaultWidth, formatter: NewFormatter(decorated)}
	out := &Output{w: w, s: settings, decorated: decorated}
	settings.streams = []*Output{out}
	if errW != nil {
		out.err = &Output{w: errW, s: settings, decorated: decorated}
		settings.streams = append(settings.streams, out.err)
	}
	return out
}

// Write formats the style tags of s and writes it without a trailing newline.
// Nothing is written when the verbosity is VerbosityQuiet.
func (o *Output) Write(s string) { o.write(VerbosityNormal, s, false) }

// Writeln writes each line followed by a newline. Called without arguments it
// writes an empty line.
func (o *Output) Writeln(lines ...string) { o.WritelnAt(VerbosityNormal, lines...) }

// Writef formats according to a format specifier, like fmt.Sprintf, then
// behaves like Write. Arguments are not escaped: wrap untrusted values with
// [Escape].
func (o *Output) Writef(format string, a ...any) {
	o.write(VerbosityNormal, fmt.Sprintf(format, a...), false)
}

// WriteAt is Write for messages that must only appear from a given verbosity
// level, e.g. out.WriteAt(console.VerbosityVerbose, "details"). It mirrors
// the verbosity argument of Symfony's OutputInterface::write(). Messages at
// VerbosityQuiet are always written.
func (o *Output) WriteAt(level Verbosity, s string) { o.write(level, s, false) }

// WritelnAt is Writeln for messages that must only appear from a given
// verbosity level.
func (o *Output) WritelnAt(level Verbosity, lines ...string) {
	if len(lines) == 0 {
		lines = []string{""}
	}
	// One lock for the whole call: the lines of a block or a table must not be
	// interleaved with what other goroutines write.
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	for _, line := range lines {
		o.writeLocked(level, line, true)
	}
}

// WriteRaw writes s as is, without interpreting style tags (Symfony:
// OutputInterface::OUTPUT_RAW).
func (o *Output) WriteRaw(s string) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	if o.s.verbosity >= VerbosityNormal {
		o.emit(s)
	}
}

func (o *Output) write(level Verbosity, s string, newline bool) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.writeLocked(level, s, newline)
}

// writeLocked must be called with o.s.mu held.
func (o *Output) writeLocked(level Verbosity, s string, newline bool) {
	if o.s.verbosity < level {
		return
	}
	s = o.s.formatter.render(s, o.decorated)
	if newline {
		s += "\n"
	}
	o.emit(s)
}

// emit must be called with o.s.mu held. Write errors are not reported: like
// fmt.Print on a closed pipe, there is nowhere left to report them.
func (o *Output) emit(s string) {
	if s == "" {
		return
	}
	_, _ = io.WriteString(o.w, s)
	o.track(s)
}

// track remembers the last two bytes that reached the stream.
func (o *Output) track(s string) {
	o.tail += s
	if len(o.tail) > 2 {
		o.tail = o.tail[len(o.tail)-2:]
	}
}

// lastChars returns the last two bytes written to this output.
func (o *Output) lastChars() string {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return o.tail
}

// noteNewline records a newline that reached the terminal without going
// through the output, i.e. the user pressing Enter after a question.
func (o *Output) noteNewline() {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.track("\n")
}

// Verbosity returns the current verbosity level.
func (o *Output) Verbosity() Verbosity {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return o.s.verbosity
}

// SetVerbosity changes the verbosity level of the output and of its error
// output.
func (o *Output) SetVerbosity(v Verbosity) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.s.verbosity = v
}

// IsQuiet reports whether the verbosity is VerbosityQuiet (-q).
func (o *Output) IsQuiet() bool { return o.Verbosity() <= VerbosityQuiet }

// IsVerbose reports whether the verbosity is at least VerbosityVerbose (-v).
func (o *Output) IsVerbose() bool { return o.Verbosity() >= VerbosityVerbose }

// IsVeryVerbose reports whether the verbosity is at least
// VerbosityVeryVerbose (-vv).
func (o *Output) IsVeryVerbose() bool { return o.Verbosity() >= VerbosityVeryVerbose }

// IsDebug reports whether the verbosity is VerbosityDebug (-vvv).
func (o *Output) IsDebug() bool { return o.Verbosity() >= VerbosityDebug }

// IsDecorated reports whether style tags are rendered as ANSI escape
// sequences on this stream. Inside an [Application] the output and its error
// output are detected separately, so that redirecting one of them to a file
// does not disable colours on the other.
func (o *Output) IsDecorated() bool {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return o.decorated
}

// SetDecorated enables or disables ANSI rendering for the output and its
// error output.
func (o *Output) SetDecorated(decorated bool) { o.setDecoration(decorated, decorated) }

// setDecoration sets the decoration of the standard and error streams
// independently.
func (o *Output) setDecoration(stdout, stderr bool) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.s.streams[0].decorated = stdout
	if len(o.s.streams) > 1 {
		o.s.streams[1].decorated = stderr
	}
	o.s.formatter.SetDecorated(stdout)
}

// Formatter returns the formatter shared by the output and its error output,
// e.g. to register custom styles. Its own decoration flag follows the
// standard stream.
func (o *Output) Formatter() *Formatter {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return o.s.formatter
}

// Width returns the line width used to lay out blocks and wrap long errors:
// the terminal width when it is known, 120 columns otherwise.
func (o *Output) Width() int {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return o.s.width
}

// SetWidth overrides the line width. Values lower than 1 are ignored.
func (o *Output) SetWidth(width int) {
	if width < 1 {
		return
	}
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.s.width = width
}

// ErrorOutput returns the output bound to the error stream. It shares the
// verbosity, decoration and formatter of o. When o has no separate error
// stream it returns o itself (Symfony: ConsoleOutputInterface::getErrorOutput()).
func (o *Output) ErrorOutput() *Output {
	if o.err == nil {
		return o
	}
	return o.err
}

// Writer returns the underlying writer, for code that needs to bypass
// formatting and verbosity (streaming a file, encoding JSON, ...).
func (o *Output) Writer() io.Writer { return o.w }
