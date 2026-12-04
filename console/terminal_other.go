//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package console

import "os"

// terminalSize cannot query the window size with the standard library alone
// on this platform: a character device is assumed to be a terminal of unknown
// width.
func terminalSize(*os.File) (isTerminal bool, width int) { return true, 0 }
