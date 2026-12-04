//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package console

import (
	"os"
	"syscall"
	"unsafe"
)

// terminalSize asks the kernel for the window size of f. The query only
// succeeds on a real terminal, so it doubles as an isatty check.
func terminalSize(f *os.File) (isTerminal bool, width int) {
	conn, err := f.SyscallConn()
	if err != nil {
		return false, 0
	}
	var size struct{ rows, cols, xpixel, ypixel uint16 }
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&size)))
	}); err != nil || errno != 0 {
		return false, 0
	}
	return true, int(size.cols)
}
