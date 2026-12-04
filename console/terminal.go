package console

import (
	"io"
	"os"
	"strconv"
	"strings"
)

// terminalInfo reports whether v is a terminal and, when known, its width in
// columns. v is a terminal when it is an *os.File in character-device mode
// that also answers the window-size query on platforms that support it, which
// rules out /dev/null.
func terminalInfo(v any) (isTerminal bool, width int) {
	f, ok := v.(*os.File)
	if !ok || f == nil {
		return false, 0
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false, 0
	}
	return terminalSize(f)
}

// detectDecoration decides whether ANSI escape sequences should be written to
// a stream when neither --ansi nor --no-ansi was given. NO_COLOR wins over
// FORCE_COLOR, which wins over terminal detection.
func detectDecoration(stream io.Writer, getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" {
		return false
	}
	if force := strings.ToLower(getenv("FORCE_COLOR")); force != "" && force != "0" && force != "false" {
		return true
	}
	if getenv("TERM") == "dumb" {
		return false
	}
	isTerminal, _ := terminalInfo(stream)
	return isTerminal
}

// detectWidth returns the line width for stdout: the terminal width, else the
// COLUMNS environment variable, else 80 for a terminal of unknown size and
// defaultWidth for anything else.
func detectWidth(stdout io.Writer, getenv func(string) string) int {
	isTerminal, width := terminalInfo(stdout)
	if width > 0 {
		return width
	}
	if columns, err := strconv.Atoi(strings.TrimSpace(getenv("COLUMNS"))); err == nil && columns > 0 {
		return columns
	}
	if isTerminal {
		return 80
	}
	return defaultWidth
}
