package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// ErrNotFound is returned when the requested row does not exist.
// Symfony: a null result, or EntityNotFoundException.
var ErrNotFound = errors.New("database: no row found")

// ErrRollbackOnly is returned by Transaction when a nested transaction
// failed but the outer function returned no error: the work is rolled back
// rather than half committed. Symfony: "Transaction commit failed because
// the transaction has been marked for rollback only."
var ErrRollbackOnly = errors.New("database: the transaction was marked for rollback by a failed nested transaction")

// DB is a database connection pool that knows its SQL dialect. It is safe
// for concurrent use. Symfony: Doctrine\DBAL\Connection.
type DB struct {
	sql     *sql.DB
	dialect Dialect
	logger  atomic.Pointer[slog.Logger]
}

type options struct {
	driver   string
	baseDir  string
	logger   *slog.Logger
	maxOpen  int
	maxIdle  int
	lifetime time.Duration
}

// Option configures Open.
type Option func(*options)

// WithDriver forces the database/sql driver instead of picking the first
// registered one that suits the URL.
func WithDriver(name string) Option { return func(o *options) { o.driver = name } }

// WithBaseDir is the directory a relative SQLite file is resolved against.
func WithBaseDir(dir string) Option { return func(o *options) { o.baseDir = dir } }

// WithLogger logs every statement at debug level, with its duration and
// never with its arguments, which may hold personal data or secrets.
func WithLogger(logger *slog.Logger) Option { return func(o *options) { o.logger = logger } }

// WithPool sizes the connection pool: the maximum number of open and idle
// connections, and how long a connection may be reused. Zero keeps the
// database/sql default. It is ignored for an in-memory SQLite database,
// which must keep exactly one connection.
func WithPool(maxOpen, maxIdle int, lifetime time.Duration) Option {
	return func(o *options) { o.maxOpen, o.maxIdle, o.lifetime = maxOpen, maxIdle, lifetime }
}

// Open prepares the connection pool of the database described by
// databaseURL. Like sql.Open it does not connect: use Ping to check that
// the database is reachable.
func Open(databaseURL string, opts ...Option) (*DB, error) {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}
	t, err := parseURL(databaseURL)
	if err != nil {
		return nil, err
	}
	driver, err := t.driver(o.driver)
	if err != nil {
		return nil, err
	}
	if t.dialect == SQLite && !t.memory {
		path := t.path
		if !filepath.IsAbs(path) && o.baseDir != "" {
			path = filepath.Join(o.baseDir, path)
		}
		// SQLite creates the file, not its directory.
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("database: cannot create the directory of the SQLite file: %w", err)
		}
	}
	pool, err := sql.Open(driver, t.dsn(driver, o.baseDir))
	if err != nil {
		return nil, fmt.Errorf("database: cannot open the %s database: %w", t.dialect, err)
	}
	if t.memory {
		// Each connection to :memory: is a distinct database: keep exactly
		// one, forever.
		pool.SetMaxOpenConns(1)
		pool.SetMaxIdleConns(1)
		pool.SetConnMaxLifetime(0)
		pool.SetConnMaxIdleTime(0)
	} else {
		if o.maxOpen > 0 {
			pool.SetMaxOpenConns(o.maxOpen)
		}
		if o.maxIdle > 0 {
			pool.SetMaxIdleConns(o.maxIdle)
		}
		if o.lifetime > 0 {
			pool.SetConnMaxLifetime(o.lifetime)
		}
	}
	db := &DB{sql: pool, dialect: t.dialect}
	db.SetLogger(o.logger)
	return db, nil
}

// SetLogger replaces the logger statements are reported to; nil disables
// the logging.
func (db *DB) SetLogger(logger *slog.Logger) { db.logger.Store(logger) }

// SQL returns the underlying pool, to tune it or to use database/sql
// directly. Statements run on it do not join the transaction of a context.
func (db *DB) SQL() *sql.DB { return db.sql }

// Dialect returns the SQL dialect of the database.
func (db *DB) Dialect() Dialect { return db.dialect }

// Ping checks that the database is reachable.
func (db *DB) Ping(ctx context.Context) error {
	if err := db.sql.PingContext(ctx); err != nil {
		return fmt.Errorf("database: cannot reach the %s database: %w", db.dialect, err)
	}
	return nil
}

// Close closes the pool.
func (db *DB) Close() error { return db.sql.Close() }

type txKey struct{ db *DB }

type txState struct {
	tx           *sql.Tx
	rollbackOnly bool
}

type executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// executor returns the transaction of the context, or the pool.
func (db *DB) executor(ctx context.Context) executor {
	if state, ok := ctx.Value(txKey{db}).(*txState); ok {
		return state.tx
	}
	return db.sql
}

// InTransaction reports whether ctx carries a transaction of this database.
func (db *DB) InTransaction(ctx context.Context) bool {
	_, ok := ctx.Value(txKey{db}).(*txState)
	return ok
}

func (db *DB) log(ctx context.Context, query string, start time.Time, err error) {
	logger := db.logger.Load()
	if logger == nil {
		return
	}
	attrs := []any{"sql", query, "duration", time.Since(start).Round(time.Microsecond).String()}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	logger.DebugContext(ctx, "database query", attrs...)
}

// Exec runs a statement that returns no rows, in the transaction of ctx if
// there is one. Placeholders are written ?.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	query = db.dialect.rebind(query)
	start := time.Now()
	result, err := db.executor(ctx).ExecContext(ctx, query, args...)
	db.log(ctx, query, start, err)
	return result, err
}

// Query runs a statement returning rows, in the transaction of ctx if there
// is one. The caller closes the rows.
func (db *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	query = db.dialect.rebind(query)
	start := time.Now()
	rows, err := db.executor(ctx).QueryContext(ctx, query, args...)
	db.log(ctx, query, start, err)
	return rows, err
}

// Transaction runs fn in a transaction: it is committed when fn returns
// nil, and rolled back when fn returns an error or panics.
// Symfony: Connection::transactional() / EntityManager::wrapInTransaction().
//
// The transaction travels in the context given to fn: use that context for
// everything that must be part of it.
//
// A Transaction called with a context that already carries one joins it:
// there is a single database transaction. If the inner function fails, the
// whole transaction is rolled back even when the outer function ignores
// the error, and Transaction then returns ErrRollbackOnly.
func (db *DB) Transaction(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	if state, ok := ctx.Value(txKey{db}).(*txState); ok {
		defer func() {
			if r := recover(); r != nil {
				state.rollbackOnly = true
				panic(r)
			}
		}()
		if err := fn(ctx); err != nil {
			state.rollbackOnly = true
			return err
		}
		return nil
	}

	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("database: cannot begin a transaction: %w", err)
	}
	state := &txState{tx: tx}
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback()
			panic(r)
		}
	}()

	fnErr := fn(context.WithValue(ctx, txKey{db}, state))
	if fnErr == nil && state.rollbackOnly {
		fnErr = ErrRollbackOnly
	}
	if fnErr != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			return errors.Join(fnErr, fmt.Errorf("database: cannot roll back: %w", rollbackErr))
		}
		return fnErr
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("database: cannot commit: %w", err)
	}
	return nil
}
