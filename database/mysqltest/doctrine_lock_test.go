package mysqltest

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/doctrinetransport"
)

// lockWaitTimeoutText and deadlockText are the texts doctrinetransport
// recognizes as a lost lock race (see its lock_internal_test.go): checked
// here against the server.
const (
	lockWaitTimeoutText = "Error 1205 (HY000): Lock wait timeout exceeded; try restarting transaction"
	deadlockText        = "Error 1213 (40001): Deadlock found when trying to get lock; try restarting transaction"
)

// scratch returns the URL of the per-test database of db, with extra
// options, and a database/sql handle on it for raw sessions.
func scratch(t *testing.T, db *database.DB, options url.Values) (string, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	names, err := database.Select[struct{ Name string }](ctx, db, "SELECT DATABASE() AS name")
	if err != nil || len(names) != 1 {
		t.Fatalf("current database: %v", err)
	}
	u, err := url.Parse(os.Getenv("TEST_MYSQL_URL"))
	if err != nil {
		t.Fatal("TEST_MYSQL_URL is not a URL")
	}
	u.Path = "/" + names[0].Name
	u.RawQuery = options.Encode()

	password, _ := u.User.Password()
	raw, err := sql.Open("mysql", u.User.Username()+":"+password+"@tcp("+u.Host+")/"+names[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return u.String(), raw
}

func session(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// The server's lock errors have the texts doctrinetransport recognizes.
func TestMySQLLockErrorTexts(t *testing.T) {
	db := open(t)
	_, raw := scratch(t, db, nil)
	ctx := context.Background()
	if _, err := raw.ExecContext(ctx, "CREATE TABLE locks (id INT PRIMARY KEY) ENGINE=InnoDB"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "INSERT INTO locks VALUES (1), (2)"); err != nil {
		t.Fatal(err)
	}
	a, b := session(t, raw), session(t, raw)
	exec := func(conn *sql.Conn, query string) error {
		_, err := conn.ExecContext(ctx, query)
		return err
	}
	for _, q := range []string{"SET SESSION innodb_lock_wait_timeout = 1", "BEGIN"} {
		if err := errors.Join(exec(a, q), exec(b, q)); err != nil {
			t.Fatal(err)
		}
	}

	// 1205: b waits for the row a holds.
	if err := exec(a, "SELECT id FROM locks WHERE id = 1 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	if err := exec(b, "SELECT id FROM locks WHERE id = 1 FOR UPDATE"); err == nil || err.Error() != lockWaitTimeoutText {
		t.Fatalf("lock wait: %v, want %q", err, lockWaitTimeoutText)
	}

	// 1213: a waits for the row b holds while b asks for the row a holds.
	if err := exec(b, "SELECT id FROM locks WHERE id = 2 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var errA error
	wg.Go(func() { errA = exec(a, "SELECT id FROM locks WHERE id = 2 FOR UPDATE") })
	time.Sleep(100 * time.Millisecond) // a is waiting
	errB := exec(b, "SELECT id FROM locks WHERE id = 1 FOR UPDATE")
	wg.Wait()
	victim := errA
	if victim == nil {
		victim = errB
	}
	if victim == nil || victim.Error() != deadlockText {
		t.Fatalf("deadlock: a=%v b=%v, want one of them %q", errA, errB, deadlockText)
	}
}

// A claim that keeps losing its lock race (here: the table is locked by
// another session, and each attempt times out with error 1205) is tried
// three times and then reported as an empty poll, not as a failure that
// would stop the worker. The message is received once the lock is gone.
func TestDoctrineTransportGivesUpOnLockConflictsAsAnEmptyPoll(t *testing.T) {
	db := open(t)
	// Every session of the transport waits one second for a lock.
	dsn, raw := scratch(t, db, url.Values{"lock_wait_timeout": {"1"}, "innodb_lock_wait_timeout": {"1"}})
	impatient, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { impatient.Close() })
	serializer := doctrinetransport.NewSerializer()
	type Ping struct {
		N int `json:"n"`
	}
	if err := doctrinetransport.Map[Ping](serializer, `App\Message\Ping`); err != nil {
		t.Fatal(err)
	}
	transport, err := doctrinetransport.New(impatient, serializer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := transport.Send(ctx, messenger.NewEnvelope(Ping{N: 1})); err != nil {
		t.Fatal(err)
	}

	locker := session(t, raw)
	if _, err := locker.ExecContext(ctx, "LOCK TABLES messenger_messages WRITE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	envelopes, err := transport.Get(ctx)
	elapsed := time.Since(start)
	if err != nil || len(envelopes) != 0 {
		t.Fatalf("Get while the table is locked = %v, %v; want an empty poll", envelopes, err)
	}
	if elapsed < 2900*time.Millisecond || elapsed > 20*time.Second {
		t.Fatalf("Get took %v, want three attempts of one second each", elapsed)
	}
	if _, err := locker.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	envelopes, err = transport.Get(ctx)
	if err != nil || len(envelopes) != 1 || envelopes[0].Message() != (Ping{N: 1}) {
		t.Fatalf("Get after the lock = %v, %v", envelopes, err)
	}
}
