package console

import (
	"context"
	"strings"
	"testing"
)

// pad right-pads s with spaces up to the tester line width.
func pad(s string) string {
	if n := testerWidth - Width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

// isolateEnv neutralises the environment variables read by Application.Run,
// for the tests that call it directly instead of going through a tester.
func isolateEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"SHELL_VERBOSITY", "NO_COLOR", "FORCE_COLOR", "COLUMNS"} {
		t.Setenv(key, "")
	}
}

// noop is a command body that does nothing.
func noop(context.Context, *Input, *Output) error { return nil }
