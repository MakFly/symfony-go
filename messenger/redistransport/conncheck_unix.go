//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package redistransport

import (
	"bufio"
	"crypto/tls"
	"errors"
	"net"
	"syscall"
)

// connAlive tells whether a connection that sat idle between two commands
// is still open, without blocking and without consuming anything: the server
// closes connections on restart, CLIENT KILL or idle timeout, and a command
// written on such a connection would fail half way, leaving it unknown
// whether it ran.
func connAlive(conn net.Conn, rd *bufio.Reader) bool {
	if rd != nil && rd.Buffered() > 0 {
		// A reply nobody asked for: the protocol is out of step.
		return false
	}
	raw, isTLS := conn, false
	if t, ok := conn.(*tls.Conn); ok {
		raw, isTLS = t.NetConn(), true
	}
	sc, ok := raw.(syscall.Conn)
	if !ok {
		return true
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	alive := false
	err = rc.Read(func(fd uintptr) bool {
		var buf [1]byte
		// The socket is non-blocking: no data is EAGAIN, a closed peer is 0.
		n, _, err := syscall.Recvfrom(int(fd), buf[:], syscall.MSG_PEEK)
		switch {
		case err == nil && n == 0:
			alive = false
		case err == nil:
			// Plain RESP: unsolicited bytes mean the stream is out of step.
			// TLS: the server may legitimately send records (session
			// tickets) that the next read processes.
			alive = isTLS
		case errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK):
			alive = true
		default:
			alive = false
		}
		return true
	})
	return err == nil && alive
}
