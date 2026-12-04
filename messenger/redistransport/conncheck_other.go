//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package redistransport

import (
	"bufio"
	"net"
)

// connAlive cannot peek at the socket on this platform: a connection closed
// by the server is only noticed when a command fails on it.
func connAlive(_ net.Conn, rd *bufio.Reader) bool {
	return rd == nil || rd.Buffered() == 0
}
