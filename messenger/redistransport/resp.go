package redistransport

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A small Redis client speaking RESP2 over one connection, enough for the
// transport: no pipelining, no pool. A mutex serializes the commands: the
// transport favours correctness over throughput.

const (
	// Defaults applied when the DSN does not set timeout / read_timeout.
	defaultDialTimeout = 5 * time.Second
	defaultIOTimeout   = 10 * time.Second

	// Redis refuses bulk strings above 512 MB; anything larger is a
	// corrupted stream, not a value to allocate.
	maxBulkLength  = 512 << 20
	maxArrayLength = 1 << 24
)

// serverError is an error reply of the server ("-ERR …", "-NOGROUP …"). The
// connection is still usable after it.
type serverError string

func (e serverError) Error() string { return "redis: " + string(e) }

// code returns the first word of the error, its kind: ERR, NOGROUP, BUSYGROUP…
func (e serverError) code() string {
	code, _, _ := strings.Cut(string(e), " ")
	return code
}

// connError is a failure of the connection itself: dial, I/O, protocol. The
// connection was closed; the next command opens a new one.
type connError struct {
	op  string
	err error
}

func (e *connError) Error() string { return "redis: " + e.op + ": " + e.err.Error() }
func (e *connError) Unwrap() error { return e.err }

// connConfig is what is needed to open a connection. It holds the password:
// it is never formatted into an error or a log.
type connConfig struct {
	network     string // "tcp" or "unix"
	address     string // host:port or socket path
	tls         *tls.Config
	username    string
	password    string
	db          int
	dialTimeout time.Duration
	ioTimeout   time.Duration
}

// String describes the connection without its credentials.
func (c connConfig) String() string {
	scheme := "redis"
	if c.tls != nil {
		scheme = "rediss"
	}
	return scheme + "://" + c.address
}

type client struct {
	cfg connConfig
	// dial opens the raw connection; replaced in tests.
	dial func(ctx context.Context, network, address string) (net.Conn, error)

	mu   sync.Mutex
	conn net.Conn
	rd   *bufio.Reader
	wr   *bufio.Writer
	// generation counts the connections opened, so that the transport can
	// tell that a new one replaced the previous.
	generation uint64
}

func newClient(cfg connConfig) *client {
	if cfg.dialTimeout <= 0 {
		cfg.dialTimeout = defaultDialTimeout
	}
	if cfg.ioTimeout <= 0 {
		cfg.ioTimeout = defaultIOTimeout
	}
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	return &client{cfg: cfg, dial: dialer.DialContext}
}

// Do sends one command and returns its reply: string, int64, nil, []any or,
// for an error reply, a serverError as the error.
func (c *client) Do(ctx context.Context, args ...string) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil && !connAlive(c.conn, c.rd) {
		// Closed by the server between two commands (restart, CLIENT KILL,
		// idle timeout): nothing was sent on it, a new one is safe.
		c.closeLocked()
	}
	if c.conn == nil {
		if err := c.connectLocked(ctx); err != nil {
			return nil, err
		}
	}
	return c.roundTripLocked(ctx, args)
}

// currentGeneration returns the number of connections opened so far.
func (c *client) currentGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// roundTripLocked writes a command and reads its reply on the open
// connection, closing it on any failure but an error reply.
func (c *client) roundTripLocked(ctx context.Context, args []string) (any, error) {
	deadline := time.Now().Add(c.cfg.ioTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn := c.conn
	if err := conn.SetDeadline(deadline); err != nil {
		c.closeLocked()
		return nil, &connError{op: "set deadline", err: err}
	}
	// Cancelling the context interrupts the I/O in progress.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	reply, err := c.exchange(args)
	if !stop() || (err != nil && ctx.Err() != nil) {
		// The context was cancelled during the exchange: the connection
		// may hold a partial reply.
		c.closeLocked()
		return nil, ctx.Err()
	}
	if ctxDeadline, ok := ctx.Deadline(); ok && err != nil && !deadline.Before(ctxDeadline) && !time.Now().Before(ctxDeadline) {
		// The deadline of the context, which the connection's was set to,
		// passed a moment before the context noticed.
		c.closeLocked()
		return nil, context.DeadlineExceeded
	}
	if err != nil {
		var replyErr serverError
		if errors.As(err, &replyErr) {
			return nil, replyErr
		}
		c.closeLocked()
		return nil, err
	}
	return reply, nil
}

func (c *client) exchange(args []string) (any, error) {
	writeCommand(c.wr, args)
	if err := c.wr.Flush(); err != nil {
		return nil, &connError{op: "write", err: err}
	}
	reply, err := readReply(c.rd, 0)
	if err != nil {
		var replyErr serverError
		if errors.As(err, &replyErr) {
			return nil, err
		}
		return nil, &connError{op: "read", err: err}
	}
	return reply, nil
}

// connectLocked dials, then authenticates and selects the database.
func (c *client) connectLocked(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, c.cfg.dialTimeout)
	defer cancel()
	conn, err := c.dial(dialCtx, c.cfg.network, c.cfg.address)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &connError{op: "connect to " + c.cfg.String(), err: err}
	}
	if c.cfg.tls != nil {
		tlsConn := tls.Client(conn, c.cfg.tls)
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			_ = conn.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &connError{op: "TLS handshake with " + c.cfg.String(), err: err}
		}
		conn = tlsConn
	}
	c.conn, c.rd, c.wr = conn, bufio.NewReader(conn), bufio.NewWriter(conn)
	c.generation++

	if c.cfg.password != "" || c.cfg.username != "" {
		auth := []string{"AUTH", c.cfg.password}
		switch {
		case c.cfg.username != "" && c.cfg.password != "":
			auth = []string{"AUTH", c.cfg.username, c.cfg.password}
		case c.cfg.password == "":
			// Symfony sends the user alone as the password: redis://user:@host.
			auth = []string{"AUTH", c.cfg.username}
		}
		if _, err := c.roundTripLocked(ctx, auth); err != nil {
			c.closeLocked()
			var replyErr serverError
			if errors.As(err, &replyErr) {
				// The reply never contains the password; the command does,
				// and is not quoted.
				return fmt.Errorf("redis: authentication to %s failed: %s", c.cfg.String(), string(replyErr))
			}
			return err
		}
	}
	if c.cfg.db != 0 {
		if _, err := c.roundTripLocked(ctx, []string{"SELECT", strconv.Itoa(c.cfg.db)}); err != nil {
			c.closeLocked()
			return fmt.Errorf("redis: cannot select the database %d: %w", c.cfg.db, err)
		}
	}
	return nil
}

func (c *client) closeLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn, c.rd, c.wr = nil, nil, nil
}

// Close closes the connection; the next command opens a new one.
func (c *client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeLocked()
	return nil
}

func writeCommand(w *bufio.Writer, args []string) {
	w.WriteByte('*')
	w.WriteString(strconv.Itoa(len(args)))
	w.WriteString("\r\n")
	for _, arg := range args {
		w.WriteByte('$')
		w.WriteString(strconv.Itoa(len(arg)))
		w.WriteString("\r\n")
		w.WriteString(arg)
		w.WriteString("\r\n")
	}
}

var errProtocol = errors.New("protocol error")

// readReply reads one RESP2 reply. An error reply is returned as a
// serverError; anything else that goes wrong is an I/O or protocol error.
// The error replies nested in an array (EXEC, scripts) are returned as
// serverError values inside the array.
func readReply(r *bufio.Reader, depth int) (any, error) {
	if depth > 16 {
		return nil, fmt.Errorf("%w: replies nested too deeply", errProtocol)
	}
	line, err := readLine(r)
	if err != nil {
		return nil, err
	}
	if len(line) == 0 {
		return nil, fmt.Errorf("%w: empty line", errProtocol)
	}
	body := line[1:]
	switch line[0] {
	case '+':
		return body, nil
	case '-':
		return nil, serverError(body)
	case ':':
		n, err := strconv.ParseInt(body, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: bad integer %q", errProtocol, body)
		}
		return n, nil
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil || n < -1 || n > maxBulkLength {
			return nil, fmt.Errorf("%w: bad bulk length %q", errProtocol, body)
		}
		if n == -1 {
			return nil, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		if buf[n] != '\r' || buf[n+1] != '\n' {
			return nil, fmt.Errorf("%w: bulk string not terminated by CRLF", errProtocol)
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil || n < -1 || n > maxArrayLength {
			return nil, fmt.Errorf("%w: bad array length %q", errProtocol, body)
		}
		if n == -1 {
			return nil, nil
		}
		items := make([]any, 0, min(n, 1024))
		for range n {
			item, err := readReply(r, depth+1)
			if err != nil {
				var replyErr serverError
				if !errors.As(err, &replyErr) {
					return nil, err
				}
				item = replyErr
			}
			items = append(items, item)
		}
		return items, nil
	}
	return nil, fmt.Errorf("%w: unexpected reply type %q", errProtocol, line[0])
}

// readLine reads a line ending with CRLF, without it.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return "", fmt.Errorf("%w: line too long", errProtocol)
		}
		return "", err
	}
	if len(line) < 2 || line[len(line)-2] != '\r' {
		return "", fmt.Errorf("%w: line not terminated by CRLF", errProtocol)
	}
	return string(line[:len(line)-2]), nil
}

// Helpers reading replies.

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asInt(v any) (int64, bool) {
	switch v := v.(type) {
	case int64:
		return v, true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func asArray(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func unexpected(command string, reply any) error {
	return fmt.Errorf("redis: unexpected reply to %s: %T", command, reply)
}
