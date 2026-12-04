package redistransport

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

// fakeServer speaks enough RESP to test the client: it reads commands and
// answers with what reply returns, raw RESP; "" closes the connection
// without answering, "hang" never answers.
type fakeServer struct {
	t        *testing.T
	listener net.Listener
	reply    func(conn int, cmd []string) string

	mu       sync.Mutex
	commands [][]string
	conns    int
	open     []net.Conn
}

// dropAll closes the connections the server accepted, as a restart or
// CLIENT KILL does.
func (s *fakeServer) dropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.open {
		_ = conn.Close()
	}
	s.open = nil
}

func startFake(t *testing.T, listener net.Listener, reply func(conn int, cmd []string) string) *fakeServer {
	t.Helper()
	s := &fakeServer{t: t, listener: listener, reply: reply}
	done := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns++
			s.open = append(s.open, conn)
			n := s.conns
			s.mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				go func() { <-done; _ = conn.Close() }()
				s.serve(n, conn, done)
			}()
		}
	}()
	return s
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (s *fakeServer) serve(n int, conn net.Conn, done chan struct{}) {
	r := bufio.NewReader(conn)
	for {
		cmd, err := readCommand(r)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		s.mu.Unlock()
		answer := s.reply(n, cmd)
		switch answer {
		case "":
			return
		case "hang":
			<-done
			return
		}
		if _, err := conn.Write([]byte(answer)); err != nil {
			return
		}
	}
}

func (s *fakeServer) addr() string { return s.listener.Addr().String() }

func (s *fakeServer) seen() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]string(nil), s.commands...)
}

func (s *fakeServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

// readCommand reads an array of bulk strings, as clients send commands.
func readCommand(r *bufio.Reader) ([]string, error) {
	reply, err := readReply(r, 0)
	if err != nil {
		return nil, err
	}
	items, ok := reply.([]any)
	if !ok {
		return nil, errors.New("not a command")
	}
	cmd := make([]string, len(items))
	for i, item := range items {
		cmd[i], _ = item.(string)
	}
	return cmd, nil
}

func pong(int, []string) string { return "+PONG\r\n" }

func testClient(t *testing.T, dsn string) *client {
	t.Helper()
	p, err := parseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(p.conn)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestWriteCommand(t *testing.T) {
	var buf strings.Builder
	w := bufio.NewWriter(&buf)
	writeCommand(w, []string{"XADD", "s", "*", "message", "é\r\n", ""})
	_ = w.Flush()
	want := "*6\r\n$4\r\nXADD\r\n$1\r\ns\r\n$1\r\n*\r\n$7\r\nmessage\r\n$4\r\né\r\n\r\n$0\r\n\r\n"
	if buf.String() != want {
		t.Fatalf("got %q", buf.String())
	}
}

func TestReadReply(t *testing.T) {
	for raw, want := range map[string]any{
		"+OK\r\n":                        "OK",
		":-42\r\n":                       int64(-42),
		"$5\r\nhe\r\no\r\n":              "he\r\no",
		"$0\r\n\r\n":                     "",
		"$-1\r\n":                        nil,
		"*-1\r\n":                        nil,
		"*0\r\n":                         []any{},
		"*2\r\n*1\r\n:1\r\n$-1\r\n":      []any{[]any{int64(1)}, nil},
		"*2\r\n-ERR inner\r\n+fine\r\n":  []any{serverError("ERR inner"), "fine"},
		"*3\r\n$1\r\na\r\n:2\r\n+c\r\n":  []any{"a", int64(2), "c"},
		"$3\r\n\x00\xff\n\r\n":           "\x00\xff\n",
		"*1\r\n*2\r\n$2\r\nid\r\n*0\r\n": []any{[]any{"id", []any{}}},
	} {
		got, err := readReply(bufio.NewReader(strings.NewReader(raw)), 0)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %#v, %v; want %#v", raw, got, err, want)
		}
	}

	_, err := readReply(bufio.NewReader(strings.NewReader("-NOGROUP No such key\r\n")), 0)
	var replyErr serverError
	if !errors.As(err, &replyErr) || replyErr.code() != "NOGROUP" {
		t.Fatalf("err = %v", err)
	}

	for _, raw := range []string{
		"", "\r\n", "?\r\n", "+no crlf\n", ":12a\r\n", "$-2\r\n", "$999999999999\r\n", "$3\r\nabcd\r\n",
		"$5\r\nab", "*99999999999\r\n", "*2\r\n:1\r\n", strings.Repeat("*1\r\n", 40) + ":1\r\n",
		"+" + strings.Repeat("x", 8192) + "\r\n",
	} {
		_, err := readReply(bufio.NewReader(strings.NewReader(raw)), 0)
		if err == nil || errors.As(err, &replyErr) {
			t.Errorf("%q: err = %v, want an I/O or protocol error", raw, err)
		}
	}
}

func TestClientAuthenticatesAndSelects(t *testing.T) {
	server := startFake(t, listenTCP(t), func(_ int, cmd []string) string {
		if cmd[0] == "AUTH" && cmd[len(cmd)-1] != "p@ss w:rd" {
			return "-WRONGPASS invalid username-password pair or user is disabled.\r\n"
		}
		return "+OK\r\n"
	})
	for dsn, want := range map[string][]string{
		"redis://u%40x:p%40ss%20w%3Ard@" + server.addr() + "?dbindex=3": {"AUTH", "u@x", "p@ss w:rd"},
		"redis://:p%40ss%20w%3Ard@" + server.addr():                     {"AUTH", "p@ss w:rd"},
		"redis://default:p%40ss%20w%3Ard@" + server.addr():              {"AUTH", "p@ss w:rd"},
		"redis://p%40ss%20w%3Ard@" + server.addr():                      {"AUTH", "p@ss w:rd"},
		"redis://ignored@" + server.addr() + "?auth=p%40ss+w%3Ard":      {"AUTH", "p@ss w:rd"},
	} {
		before := len(server.seen())
		c := testClient(t, dsn)
		if _, err := c.Do(context.Background(), "PING"); err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		got := server.seen()[before:]
		if !reflect.DeepEqual(got[0], want) {
			t.Errorf("%s: sent %q, want %q", dsn, got[0], want)
		}
		if strings.Contains(dsn, "dbindex=3") && !reflect.DeepEqual(got[1], []string{"SELECT", "3"}) {
			t.Errorf("%s: sent %q", dsn, got)
		}
	}

	// No credentials: no AUTH.
	before := len(server.seen())
	if _, err := testClient(t, "redis://"+server.addr()).Do(context.Background(), "PING"); err != nil {
		t.Fatal(err)
	}
	if got := server.seen()[before:]; len(got) != 1 || got[0][0] != "PING" {
		t.Fatalf("sent %q", got)
	}

	// A wrong password: the error says so, without the password.
	_, err := testClient(t, "redis://user:Sup3rS3cret@"+server.addr()).Do(context.Background(), "PING")
	if err == nil || !strings.Contains(err.Error(), "WRONGPASS") || strings.Contains(err.Error(), "Sup3rS3cret") {
		t.Fatalf("err = %v", err)
	}
}

func TestClientReconnectsWhenTheServerClosedTheConnection(t *testing.T) {
	server := startFake(t, listenTCP(t), func(conn int, cmd []string) string {
		if cmd[0] == "QUIT" {
			return "" // closes, like CLIENT KILL or a restart
		}
		return ":" + strconv.Itoa(conn) + "\r\n"
	})
	c := testClient(t, "redis://"+server.addr())
	ctx := context.Background()
	if n, err := c.Do(ctx, "PING"); err != nil || n != int64(1) {
		t.Fatalf("got %v, %v", n, err)
	}
	// The server closes the connection while answering QUIT: that command
	// fails, it was on the wire.
	if _, err := c.Do(ctx, "QUIT"); err == nil {
		t.Fatal("a command whose reply never came must fail")
	}
	// The next one goes through a new connection.
	if n, err := c.Do(ctx, "PING"); err != nil || n != int64(2) {
		t.Fatalf("got %v, %v", n, err)
	}

	// Closed between two commands: noticed before writing, transparently.
	server2 := startFake(t, listenTCP(t), func(conn int, cmd []string) string {
		return ":" + strconv.Itoa(conn) + "\r\n"
	})
	c2 := testClient(t, "redis://"+server2.addr())
	if n, err := c2.Do(ctx, "PING"); err != nil || n != int64(1) {
		t.Fatalf("got %v, %v", n, err)
	}
	c2.mu.Lock()
	generation := c2.generation
	c2.mu.Unlock()
	server2.dropAll()
	// Between two commands: the close has reached the client.
	time.Sleep(50 * time.Millisecond)
	if n, err := c2.Do(ctx, "PING"); err != nil || n != int64(2) {
		t.Fatalf("the closed connection was not noticed before the command: %v, %v", n, err)
	}
	if c2.currentGeneration() != generation+1 {
		t.Fatal("generation not incremented")
	}
}

func TestClientHonoursContextAndTimeouts(t *testing.T) {
	server := startFake(t, listenTCP(t), func(_ int, cmd []string) string {
		if cmd[0] == "SLOW" {
			return "hang"
		}
		return "+PONG\r\n"
	})
	c := testClient(t, "redis://"+server.addr())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Do(ctx, "SLOW"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("the cancellation did not interrupt the read")
	}
	// The connection with a reply in flight was dropped; a new one works.
	if reply, err := c.Do(context.Background(), "PING"); err != nil || reply != "PONG" {
		t.Fatalf("got %v, %v", reply, err)
	}
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := c.Do(cancelled, "PING"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}

	// read_timeout bounds a reply that does not come.
	slow := testClient(t, "redis://"+server.addr()+"?read_timeout=0.05")
	var conn *connError
	if _, err := slow.Do(context.Background(), "SLOW"); !errors.As(err, &conn) {
		t.Fatalf("err = %v", err)
	}

	// Nothing listens: a connection error that names the address, not the
	// password.
	l := listenTCP(t)
	addr := l.Addr().String()
	_ = l.Close()
	_, err := testClient(t, "redis://:Sup3rS3cret@"+addr+"?timeout=0.5").Do(context.Background(), "PING")
	if !errors.As(err, &conn) || !strings.Contains(err.Error(), addr) || strings.Contains(err.Error(), "Sup3rS3cret") {
		t.Fatalf("err = %v", err)
	}
}

func TestClientIsSafeForConcurrentUse(t *testing.T) {
	server := startFake(t, listenTCP(t), func(_ int, cmd []string) string {
		return "$" + strconv.Itoa(len(cmd[1])) + "\r\n" + cmd[1] + "\r\n"
	})
	c := testClient(t, "redis://"+server.addr())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				want := strconv.Itoa(i*100 + j)
				if got, err := c.Do(context.Background(), "ECHO", want); err != nil || got != want {
					t.Errorf("got %v, %v; want %s", got, err, want)
				}
			}
		}()
	}
	wg.Wait()
	if server.connections() != 1 {
		t.Fatalf("%d connections", server.connections())
	}
}

func TestClientOverTLSAndUnixSocket(t *testing.T) {
	certPEM, keyPEM := selfSigned(t)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	listener := tls.NewListener(listenTCP(t), &tls.Config{Certificates: []tls.Certificate{cert}})
	server := startFake(t, listener, pong)
	_, port, _ := net.SplitHostPort(server.addr())
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// The certificate is for "localhost".
	for _, dsn := range []string{
		"rediss://localhost:" + port + "?ssl[cafile]=" + ca,
		"rediss://127.0.0.1:" + port + "?ssl[cafile]=" + ca + "&ssl[peer_name]=localhost",
		"rediss://127.0.0.1:" + port + "?ssl[cafile]=" + ca + "&ssl[verify_peer_name]=0",
		"rediss://127.0.0.1:" + port + "?ssl[verify_peer]=false",
	} {
		if reply, err := testClient(t, dsn).Do(ctx, "PING"); err != nil || reply != "PONG" {
			t.Errorf("%s: %v, %v", dsn, reply, err)
		}
	}
	for _, dsn := range []string{
		"rediss://localhost:" + port,                              // unknown authority
		"rediss://127.0.0.1:" + port + "?ssl[cafile]=" + ca,       // wrong name
		"rediss://localhost:" + port + "?ssl[verify_peer_name]=0", // still an unknown authority
	} {
		if _, err := testClient(t, dsn).Do(ctx, "PING"); err == nil {
			t.Errorf("%s: the certificate must be refused", dsn)
		}
	}

	dir, err := os.MkdirTemp("", "rt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "r.sock")
	unixListener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	startFake(t, unixListener, pong)
	if reply, err := testClient(t, "redis://"+socket+"?stream=s").Do(ctx, "PING"); err != nil || reply != "PONG" {
		t.Fatalf("unix socket: %v, %v", reply, err)
	}
}

func selfSigned(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestGetAbsorbsAnOutageThenReportsIt(t *testing.T) {
	l := listenTCP(t)
	addr := l.Addr().String()
	_ = l.Close()
	clock := &manualClock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	serializer := symfonyserializer.NewSerializer()
	if err := symfonyserializer.Map[OrderPaid](serializer, orderPaidClass); err != nil {
		t.Fatal(err)
	}
	transport, err := New("redis://:Sup3rS3cret@"+addr+"?timeout=0.5", serializer, WithClock(clock.Now), OutageTolerance(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range 2 {
		if envelopes, err := transport.Get(ctx); err != nil || len(envelopes) != 0 {
			t.Fatalf("Get = %v, %v; want an empty poll during the outage", envelopes, err)
		}
		clock.Advance(30 * time.Second)
	}
	_, err = transport.Get(ctx)
	if err == nil || !strings.Contains(err.Error(), "failing for 1m") || strings.Contains(err.Error(), "Sup3rS3cret") {
		t.Fatalf("err = %v", err)
	}
	// Send and the others report at once: the caller decides.
	var conn *connError
	if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{})); !errors.As(err, &conn) || strings.Contains(err.Error(), "Sup3rS3cret") {
		t.Fatalf("Send: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := transport.Get(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
