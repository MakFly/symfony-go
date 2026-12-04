package messengerbundle_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messengerbundle"
)

type sendEmail struct {
	To string `json:"to"`
}

type auditLog struct {
	Action string
}

type mailHandler struct {
	sent []string
	fail bool
}

func (h *mailHandler) RegisterHandlers(r *messenger.HandlerRegistry) {
	messenger.Handle(r, h.send)
	messenger.Handle(r, func(context.Context, auditLog) error { h.sent = append(h.sent, "audit"); return nil })
}

func (h *mailHandler) send(_ context.Context, m sendEmail) error {
	if h.fail {
		return errors.New("smtp is down")
	}
	h.sent = append(h.sent, m.To)
	return nil
}

func boot(t *testing.T, handler *mailHandler, configure func(*messengerbundle.Config)) (*framework.Kernel, string, error) {
	t.Helper()
	dir := t.TempDir()
	kernel := framework.NewKernel("test", true, framework.Options{
		ProjectDir: dir,
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Secret = "a-long-random-secret-for-tests"
					cfg.Logger = slog.New(slog.DiscardHandler)
				}),
				messengerbundle.New(configure),
			}
		},
		Services: func(services *di.Builder) {
			if handler != nil {
				services.Set(handler)
			}
		},
	})
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return kernel, dir, kernel.Boot()
}

func run(t *testing.T, kernel *framework.Kernel, id string, args ...string) (int, string) {
	t.Helper()
	cmd, err := di.GetNamed[console.Command](kernel.Container(), id)
	if err != nil {
		t.Fatal(err)
	}
	tester := console.NewCommandTester(cmd)
	code := tester.Execute(context.Background(), args...)
	return code, tester.Display() + tester.ErrorDisplay()
}

func TestBusWorkerAndFailureTransport(t *testing.T) {
	handler := &mailHandler{}
	kernel, _, err := boot(t, handler, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", "in-memory://")
		cfg.Transport("failed", "in-memory://")
		cfg.FailureTransport = "failed"
		cfg.Retry = messenger.NewMultiplierRetryStrategy(0, 0, 1, 0, 0)
		messengerbundle.Route[sendEmail](cfg, "async")
	})
	if err != nil {
		t.Fatal(err)
	}
	bus, err := di.Get[messenger.Bus](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Not routed: handled at once. Routed: waits for a worker.
	if _, err := bus.Dispatch(ctx, auditLog{Action: "login"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(ctx, sendEmail{To: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(handler.sent, ",") != "audit" {
		t.Fatalf("sent = %v", handler.sent)
	}
	if _, out := run(t, kernel, "console.command.messenger_stats"); !strings.Contains(out, "async") {
		t.Fatalf("stats: %s", out)
	}

	code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty")
	if code != 0 || strings.Join(handler.sent, ",") != "audit,ada@example.com" {
		t.Fatalf("consume: code=%d sent=%v\n%s", code, handler.sent, out)
	}

	// A failing message ends in the failure transport, and can be retried.
	handler.fail = true
	if _, err := bus.Dispatch(ctx, sendEmail{To: "bob@example.com"}); err != nil {
		t.Fatal(err)
	}
	code, out = run(t, kernel, "console.command.messenger_consume", "--stop-when-empty")
	if code != 0 || !strings.Contains(out, "smtp is down") {
		t.Fatalf("consume: code=%d\n%s", code, out)
	}
	code, out = run(t, kernel, "console.command.messenger_failed_retry")
	if code != 1 || !strings.Contains(out, "failed again and remains") {
		t.Fatalf("failed:retry while still failing: code=%d\n%s", code, out)
	}
	handler.fail = false
	code, out = run(t, kernel, "console.command.messenger_failed_retry")
	if code != 0 || !strings.Contains(out, "All failed messages were handled") {
		t.Fatalf("failed:retry: code=%d\n%s", code, out)
	}
	if got := strings.Join(handler.sent, ","); got != "audit,ada@example.com,bob@example.com" {
		t.Fatalf("sent = %s", got)
	}

	if code, out := run(t, kernel, "console.command.messenger_consume", "nope"); code == 0 || !strings.Contains(out, "does not exist") {
		t.Fatalf("unknown receiver: code=%d\n%s", code, out)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume", "--limit=0"); code == 0 || !strings.Contains(out, "positive integer") {
		t.Fatalf("bad limit: code=%d\n%s", code, out)
	}
}

func TestFileTransportIsRelativeToTheProject(t *testing.T) {
	handler := &mailHandler{}
	kernel, dir, err := boot(t, handler, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", "file://var/messenger/async")
		messengerbundle.Route[sendEmail](cfg, "async")
	})
	if err != nil {
		t.Fatal(err)
	}
	bus := di.MustGet[messenger.Bus](kernel.Container())
	if _, err := bus.Dispatch(context.Background(), sendEmail{To: "durable@example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "var", "messenger", "async")); err != nil {
		t.Fatalf("the spool must live in the project: %v", err)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty"); code != 0 || len(handler.sent) != 1 {
		t.Fatalf("consume: code=%d sent=%v\n%s", code, handler.sent, out)
	}
}

func TestMisconfigurationStopsTheBoot(t *testing.T) {
	tests := map[string]struct {
		configure func(*messengerbundle.Config)
		want      string
	}{
		"unknown failure transport": {func(cfg *messengerbundle.Config) { cfg.FailureTransport = "failed" }, "not a declared transport"},
		"empty transport dsn":       {func(cfg *messengerbundle.Config) { cfg.Transport("async", "") }, "empty DSN"},
		"unknown transport scheme":  {func(cfg *messengerbundle.Config) { cfg.Transport("async", "amqp://guest:guest@localhost") }, `transport "async"`},
		"doctrine without database": {func(cfg *messengerbundle.Config) { cfg.Transport("go", "doctrine://default?queue_name=go") }, "enable the DatabaseBundle"},
		"PHP class mapped twice": {func(cfg *messengerbundle.Config) {
			messengerbundle.PHPClass[sendEmail](cfg, `App\Message\SendEmail`)
			messengerbundle.PHPClass[auditLog](cfg, `App\Message\SendEmail`)
		}, "already mapped"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, _, err := boot(t, nil, tt.configure)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "guest:guest") {
				t.Fatalf("the error leaks the credentials of the DSN: %v", err)
			}
		})
	}

	// Without any transport every message is handled synchronously.
	kernel, _, err := boot(t, &mailHandler{}, func(*messengerbundle.Config) {})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume"); code == 0 || !strings.Contains(out, "no transport to consume") {
		t.Fatalf("consume: %d %s", code, out)
	}
	if code, out := run(t, kernel, "console.command.messenger_failed_retry"); code == 0 || !strings.Contains(out, "no failure transport") {
		t.Fatalf("failed:retry: %d %s", code, out)
	}

	bare := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
		return []framework.Bundle{messengerbundle.New()}
	}})
	if err := bare.Boot(); err == nil || !strings.Contains(err.Error(), "MessengerBundle needs FrameworkBundle") {
		t.Fatalf("err = %v", err)
	}
}

func TestTransportFactoryOfTheApplication(t *testing.T) {
	handler := &mailHandler{}
	var seen messengerbundle.FactoryContext
	kernel, _, err := boot(t, handler, func(cfg *messengerbundle.Config) {
		// A transport the framework does not know, brought by the application.
		cfg.TransportFactory("memq://", func(dsn string, fc messengerbundle.FactoryContext) (messenger.Transport, error) {
			if dsn != "memq://local?size=10" {
				return nil, errors.New("unexpected DSN")
			}
			seen = fc
			return messenger.NewInMemoryTransport(), nil
		})
		cfg.Transport("async", "memq://local?size=10")
		messengerbundle.Route[sendEmail](cfg, "async")
		messengerbundle.PHPClass[sendEmail](cfg, `App\Message\SendEmail`)
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Name != "async" || seen.Container == nil || seen.Serializer == nil || len(seen.Symfony.Classes()) != 1 {
		t.Fatalf("context = %+v", seen)
	}
	bus, err := di.Get[messenger.Bus](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(context.Background(), sendEmail{To: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty"); code != 0 || len(handler.sent) != 1 {
		t.Fatalf("consume: %d %s, sent = %v", code, out, handler.sent)
	}

	// A factory that fails, or returns nothing, stops the boot.
	for name, factory := range map[string]messengerbundle.TransportFactory{
		"error": func(string, messengerbundle.FactoryContext) (messenger.Transport, error) {
			return nil, errors.New("broker unreachable")
		},
		"nothing": func(string, messengerbundle.FactoryContext) (messenger.Transport, error) { return nil, nil },
	} {
		_, _, err := boot(t, nil, func(cfg *messengerbundle.Config) {
			cfg.TransportFactory("memq", factory)
			cfg.Transport("async", "memq://user:secret@host")
		})
		if err == nil || !strings.Contains(err.Error(), `transport "async"`) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestRedisTransport(t *testing.T) {
	// Nothing listens on port 1: the application boots anyway, the
	// connection is opened by the first command.
	kernel, _, err := boot(t, &mailHandler{}, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", "redis://:secret@127.0.0.1:1/mails?timeout=0.2")
		messengerbundle.Route[sendEmail](cfg, "async")
		messengerbundle.PHPClass[sendEmail](cfg, `App\Message\SendEmail`)
	})
	if err != nil {
		t.Fatalf("boot with Redis down: %v", err)
	}
	if code, out := run(t, kernel, "console.command.messenger_stats"); code == 0 || !strings.Contains(out, "127.0.0.1:1") || strings.Contains(out, "secret") {
		t.Fatalf("stats with Redis down: %d %s", code, out)
	}

	// A DSN the transport does not support stops the boot, without the
	// password.
	_, _, err = boot(t, nil, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", "redis://:secret@127.0.0.1:1/mails?sentinel=mymaster")
	})
	if err == nil || !strings.Contains(err.Error(), `transport "async"`) || !strings.Contains(err.Error(), "sentinel") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}

	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Log("TEST_REDIS_URL is not set: the round trip through Redis is skipped")
		return
	}
	stream := fmt.Sprintf("sfgo-bundle-test-%d", time.Now().UnixNano())
	handler := &mailHandler{}
	kernel, _, err = boot(t, handler, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", strings.TrimRight(url, "/")+"/"+stream)
		messengerbundle.Route[sendEmail](cfg, "async")
		messengerbundle.PHPClass[sendEmail](cfg, `App\Message\SendEmail`)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteRedisKey(t, url, stream) })
	bus, err := di.Get[messenger.Bus](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(context.Background(), sendEmail{To: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty"); code != 0 || len(handler.sent) != 1 || handler.sent[0] != "a@example.com" {
		t.Fatalf("consume: %d %s, sent = %v", code, out, handler.sent)
	}
}

// deleteRedisKey deletes a key with a bare RESP command, on a server
// without password (the test one).
func deleteRedisKey(t *testing.T, rawURL, key string) {
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Scheme != "redis" || u.User != nil {
		t.Logf("the stream %s is left on the server", key)
		return
	}
	conn, err := net.DialTimeout("tcp", u.Host, time.Second)
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(conn, "*2\r\n$3\r\nDEL\r\n$%d\r\n%s\r\n", len(key), key)
	if reply, err := bufio.NewReader(conn).ReadString('\n'); err != nil || reply != ":1\r\n" {
		t.Errorf("cleanup: DEL %s = %q, %v", key, reply, err)
	}
}

func TestKeepaliveOption(t *testing.T) {
	handler := &mailHandler{}
	kernel, _, err := boot(t, handler, func(cfg *messengerbundle.Config) {
		cfg.Transport("async", "in-memory://")
		cfg.Transport("failed", "in-memory://")
		cfg.FailureTransport = "failed"
		messengerbundle.Route[sendEmail](cfg, "async")
	})
	if err != nil {
		t.Fatal(err)
	}
	bus, _ := di.Get[messenger.Bus](kernel.Container())
	if _, err := bus.Dispatch(context.Background(), sendEmail{To: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"--keepalive=-1", "--keepalive=soon"} {
		if code, out := run(t, kernel, "console.command.messenger_consume", bad); code == 0 || !strings.Contains(out, `"keepalive" must be a number of seconds`) {
			t.Errorf("messenger:consume %s: %d %s", bad, code, out)
		}
	}
	if len(handler.sent) != 0 {
		t.Fatal("an invalid option must not consume anything")
	}
	// messenger:failed:retry knows the option too.
	if code, out := run(t, kernel, "console.command.messenger_failed_retry", "--keepalive=10"); code != 0 {
		t.Fatalf("failed:retry: %d %s", code, out)
	}
	// Accepted, 0 included (keep-alive off).
	if code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty", "--keepalive=0"); code != 0 || len(handler.sent) != 1 {
		t.Fatalf("consume: %d %s, sent = %v", code, out, handler.sent)
	}
	if code, out := run(t, kernel, "console.command.messenger_consume", "--stop-when-empty", "--keepalive=5"); code != 0 {
		t.Fatalf("consume: %d %s", code, out)
	}
}
