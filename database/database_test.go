package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// --- a recording database/sql driver ---------------------------------------

// fake records the statements it receives and answers queries from a queue,
// to check the SQL generated for each dialect without a database server.
type fake struct {
	log      []string
	results  [][][]driver.Value // one entry per query: rows of values
	columns  [][]string
	lastID   int64
	affected int64
	failOn   string
}

var current *fake

type fakeDriver struct{}

func (fakeDriver) Open(string) (driver.Conn, error) { return fakeConn{current}, nil }

type fakeConn struct{ f *fake }

func (c fakeConn) Prepare(query string) (driver.Stmt, error) { return fakeStmt{c.f, query}, nil }
func (c fakeConn) Close() error                              { return nil }
func (c fakeConn) Begin() (driver.Tx, error) {
	c.f.log = append(c.f.log, "BEGIN")
	return fakeTx{c.f}, nil
}

type fakeTx struct{ f *fake }

func (t fakeTx) Commit() error   { t.f.log = append(t.f.log, "COMMIT"); return nil }
func (t fakeTx) Rollback() error { t.f.log = append(t.f.log, "ROLLBACK"); return nil }

type fakeStmt struct {
	f     *fake
	query string
}

func (s fakeStmt) Close() error  { return nil }
func (s fakeStmt) NumInput() int { return -1 }

func (s fakeStmt) record(args []driver.Value) error {
	entry := s.query
	if len(args) > 0 {
		entry += fmt.Sprintf(" %v", args)
	}
	s.f.log = append(s.f.log, entry)
	if s.f.failOn != "" && strings.Contains(s.query, s.f.failOn) {
		return errors.New("fake failure")
	}
	return nil
}

func (s fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	if err := s.record(args); err != nil {
		return nil, err
	}
	return fakeResult{s.f}, nil
}

func (s fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	if err := s.record(args); err != nil {
		return nil, err
	}
	rows := &fakeRows{}
	if len(s.f.results) > 0 {
		rows.columns, rows.values = s.f.columns[0], s.f.results[0]
		s.f.columns, s.f.results = s.f.columns[1:], s.f.results[1:]
	}
	return rows, nil
}

type fakeResult struct{ f *fake }

func (r fakeResult) LastInsertId() (int64, error) { return r.f.lastID, nil }
func (r fakeResult) RowsAffected() (int64, error) { return r.f.affected, nil }

type fakeRows struct {
	columns []string
	values  [][]driver.Value
}

func (r *fakeRows) Columns() []string { return r.columns }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	copy(dest, r.values[0])
	r.values = r.values[1:]
	return nil
}

func init() { sql.Register("fake", fakeDriver{}) }

func openFake(t *testing.T, url string) (*DB, *fake) {
	t.Helper()
	f := &fake{lastID: 7, affected: 1}
	current = f
	db, err := Open(url, WithDriver("fake"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, f
}

func (f *fake) answer(columns []string, rows ...[]driver.Value) {
	f.columns = append(f.columns, columns)
	f.results = append(f.results, rows)
}

func (f *fake) last() string {
	if len(f.log) == 0 {
		return ""
	}
	return f.log[len(f.log)-1]
}

// --- tests -----------------------------------------------------------------

func TestParseURLAndDSN(t *testing.T) {
	tests := []struct {
		url, driver string
		dialect     Dialect
		wantDSN     string
	}{
		{"sqlite:var/data.db", "sqlite", SQLite, "file:/project/var/data.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate&_time_format=sqlite&_pragma=journal_mode(WAL)"},
		{"sqlite:///var/data.db", "sqlite", SQLite, "file:/project/var/data.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate&_time_format=sqlite&_pragma=journal_mode(WAL)"},
		{"sqlite:////abs/data.db?mode=ro", "sqlite", SQLite, "file:/abs/data.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate&_time_format=sqlite&_pragma=journal_mode(WAL)&mode=ro"},
		{"sqlite:data.db?_pragma=journal_mode(DELETE)&_pragma=cache_size(-8000)&_txlock=deferred", "sqlite", SQLite, "file:/project/data.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_time_format=sqlite&_pragma=journal_mode(DELETE)&_pragma=cache_size(-8000)&_txlock=deferred"},
		{"sqlite:data.db?_journal_mode=DELETE", "sqlite3", SQLite, "file:/project/data.db?_foreign_keys=on&_busy_timeout=5000&_txlock=immediate&_journal_mode=DELETE"},
		{"sqlite::memory:", "sqlite", SQLite, "file::memory:?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate&_time_format=sqlite"},
		{"sqlite://:memory:", "sqlite3", SQLite, "file::memory:?_foreign_keys=on&_busy_timeout=5000&_txlock=immediate"},
		{"postgresql://app:s3cret@db.internal:5432/shop?serverVersion=16&charset=utf8&sslmode=disable", "pgx", Postgres, "postgres://app:s3cret@db.internal:5432/shop?sslmode=disable"},
		{"postgres://app@localhost/shop", "pgx", Postgres, "postgres://app@localhost/shop"},
		{"mysql://app:p%40ss@127.0.0.1:3307/shop?serverVersion=8.0&charset=utf8mb4", "mysql", MySQL, "app:p@ss@tcp(127.0.0.1:3307)/shop?charset=utf8mb4&clientFoundRows=true&parseTime=true"},
		{"mariadb://root@db/shop?parseTime=false", "mysql", MySQL, "root@tcp(db:3306)/shop?clientFoundRows=true&parseTime=false"},
	}
	for _, tt := range tests {
		target, err := parseURL(tt.url)
		if err != nil {
			t.Errorf("%s: %v", tt.url, err)
			continue
		}
		if target.dialect != tt.dialect {
			t.Errorf("%s: dialect = %s", tt.url, target.dialect)
		}
		if got := target.dsn(tt.driver, "/project"); got != tt.wantDSN {
			t.Errorf("%s:\n got %s\nwant %s", tt.url, got, tt.wantDSN)
		}
	}

	for url, want := range map[string]string{
		"":                               "is DATABASE_URL defined",
		"   ":                            "is DATABASE_URL defined",
		"just-a-name":                    "no scheme",
		"oracle://u:p@h/db":              "unsupported database scheme",
		"sqlite:":                        "no file",
		"postgresql://app:s3cret@/shop":  "malformed",
		"postgresql://app:s3cret@host":   "no database name",
		"mysql://app:s3cret@host:bad/db": "malformed",
	} {
		_, err := parseURL(url)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want it to mention %q", url, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: the error leaks the password: %v", url, err)
		}
	}

	// No driver registered for the dialect: the error says what to import.
	if _, err := Open("postgresql://app@localhost/shop"); err == nil || !strings.Contains(err.Error(), "github.com/jackc/pgx/v5/stdlib") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Open("sqlite::memory:", WithDriver("nope")); err == nil || !strings.Contains(err.Error(), `"nope" is not registered`) {
		t.Fatalf("err = %v", err)
	}
}

func TestRebind(t *testing.T) {
	query := `SELECT * FROM t WHERE a = ? AND b = '?' AND "c?" = ? -- why?
AND d = ? /* really? */ AND e ?? 'key' AND f = 'it''s ?' AND g = ?`
	want := `SELECT * FROM t WHERE a = $1 AND b = '?' AND "c?" = $2 -- why?
AND d = $3 /* really? */ AND e ? 'key' AND f = 'it''s ?' AND g = $4`
	if got := Postgres.rebind(query); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := SQLite.rebind("a = ? AND b ?? ?"); got != "a = ? AND b ? ?" {
		t.Fatalf("got %s", got)
	}
	if got := Postgres.rebind("no placeholder"); got != "no placeholder" {
		t.Fatal(got)
	}
	// Unterminated constructs must not panic nor loop.
	for _, odd := range []string{"a = 'open ?", "a = ? /* open", "a = ? --", `a = "open ?`} {
		_ = Postgres.rebind(odd)
	}
}

func TestSnakeCase(t *testing.T) {
	for in, want := range map[string]string{
		"ID": "id", "Title": "title", "CreatedAt": "created_at", "AuthorID": "author_id", "HTMLBody": "html_body",
		"Address2": "address2", "A": "a", "IPAddress": "ip_address", "OAuth2Token": "o_auth2_token",
	} {
		if got := snakeCase(in); got != want {
			t.Errorf("snakeCase(%q) = %q, want %q", in, got, want)
		}
	}
}

type article struct {
	ID        int64
	AuthorID  *int64
	Title     string
	Published bool
	CreatedAt time.Time
	internal  string            //nolint:unused // unexported fields are not mapped
	Skipped   map[string]string `db:"-"`
}

func TestMappingErrors(t *testing.T) {
	db, _ := openFake(t, "sqlite::memory:")
	type badType struct {
		ID   int64
		Tags []string
	}
	type badOption struct {
		ID int64 `db:"id,primary"`
	}
	type twoKeys struct {
		A int64 `db:"a,pk"`
		B int64 `db:"b,pk"`
	}
	type autoString struct {
		Key string `db:"key,pk,auto"`
	}
	type badColumn struct {
		Name string `db:"na me"`
	}
	type duplicate struct {
		A string `db:"x"`
		B string `db:"x"`
	}
	type empty struct{}

	expect := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to mention %q", err, want)
		}
	}
	_, err := NewRepository[badType](db, "t")
	expect(err, "Tags has type []string")
	_, err = NewRepository[badOption](db, "t")
	expect(err, `unknown db option "primary"`)
	_, err = NewRepository[twoKeys](db, "t")
	expect(err, "composite keys are not supported")
	_, err = NewRepository[autoString](db, "t")
	expect(err, "marked auto but is not an integer")
	_, err = NewRepository[badColumn](db, "t")
	expect(err, `invalid column name "na me"`)
	_, err = NewRepository[duplicate](db, "t")
	expect(err, `maps the column "x" twice`)
	_, err = NewRepository[empty](db, "t")
	expect(err, "has no mapped field")
	_, err = NewRepository[int](db, "t")
	expect(err, "is not a struct")
	_, err = NewRepository[article](db, "posts; DROP TABLE users")
	expect(err, "invalid table name")
	_, err = NewRepository[article](nil, "posts")
	expect(err, "needs a database")

	repo, err := NewRepository[article](db, "blog.posts")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(repo.Columns(), ","); got != "id,author_id,title,published,created_at" {
		t.Fatalf("columns = %s", got)
	}

	// Without a primary key, reading works but key-based writes explain why not.
	type keyless struct{ Name string }
	logs, _ := NewRepository[keyless](db, "logs")
	if _, err := logs.Find(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "has no primary key") {
		t.Fatalf("err = %v", err)
	}
	if err := logs.Delete(context.Background(), &keyless{}); err == nil {
		t.Fatal("Delete without a key must fail")
	}
}

func TestGeneratedSQLPerDialect(t *testing.T) {
	ctx := context.Background()
	author := int64(3)
	when := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	row := []driver.Value{int64(9), int64(3), "Hello", true, when}
	cols := []string{"id", "author_id", "title", "published", "created_at"}

	tests := []struct {
		url                                          string
		find, findBy, insert, update, del, count, pg string
	}{
		{
			url:    "postgresql://app@localhost/shop",
			find:   `SELECT "id", "author_id", "title", "published", "created_at" FROM "posts" WHERE "id" = $1 LIMIT 1 [9]`,
			findBy: `SELECT "id", "author_id", "title", "published", "created_at" FROM "posts" WHERE "author_id" IS NULL AND "published" = $1 AND "title" IN ($2, $3) ORDER BY "created_at" DESC, "id" ASC OFFSET 20 [true a b]`,
			insert: `INSERT INTO "posts" ("author_id", "title", "published", "created_at") VALUES ($1, $2, $3, $4) RETURNING "id" [3 Hello true 2026-12-04 00:00:00 +0000 UTC]`,
			update: `UPDATE "posts" SET "author_id" = $1, "title" = $2, "published" = $3, "created_at" = $4 WHERE "id" = $5 [3 Hello true 2026-12-04 00:00:00 +0000 UTC 9]`,
			del:    `DELETE FROM "posts" WHERE "id" = $1 [9]`,
			count:  `SELECT COUNT(*) FROM "posts" WHERE "published" = $1 [false]`,
		},
		{
			url:    "mysql://app@localhost/shop",
			find:   "SELECT `id`, `author_id`, `title`, `published`, `created_at` FROM `posts` WHERE `id` = ? LIMIT 1 [9]",
			findBy: "SELECT `id`, `author_id`, `title`, `published`, `created_at` FROM `posts` WHERE `author_id` IS NULL AND `published` = ? AND `title` IN (?, ?) ORDER BY `created_at` DESC, `id` ASC LIMIT 18446744073709551615 OFFSET 20 [true a b]",
			insert: "INSERT INTO `posts` (`author_id`, `title`, `published`, `created_at`) VALUES (?, ?, ?, ?) [3 Hello true 2026-12-04 00:00:00 +0000 UTC]",
			update: "UPDATE `posts` SET `author_id` = ?, `title` = ?, `published` = ?, `created_at` = ? WHERE `id` = ? [3 Hello true 2026-12-04 00:00:00 +0000 UTC 9]",
			del:    "DELETE FROM `posts` WHERE `id` = ? [9]",
			count:  "SELECT COUNT(*) FROM `posts` WHERE `published` = ? [false]",
		},
	}
	for _, tt := range tests {
		db, f := openFake(t, tt.url)
		repo, err := NewRepository[article](db, "posts")
		if err != nil {
			t.Fatal(err)
		}

		f.answer(cols, row)
		got, err := repo.Find(ctx, 9)
		if err != nil || got.ID != 9 || got.Title != "Hello" || *got.AuthorID != 3 || !got.CreatedAt.Equal(when) {
			t.Fatalf("%s: Find = %+v, %v", db.Dialect(), got, err)
		}
		if f.last() != tt.find {
			t.Errorf("%s find:\n got %s\nwant %s", db.Dialect(), f.last(), tt.find)
		}

		f.answer(cols)
		if _, err := repo.FindBy(ctx, Criteria{"title": []string{"a", "b"}, "author_id": nil, "published": true},
			OrderBy("created_at", Desc), OrderBy("id", Asc), Offset(20)); err != nil {
			t.Fatal(err)
		}
		if f.last() != tt.findBy {
			t.Errorf("%s findBy:\n got %s\nwant %s", db.Dialect(), f.last(), tt.findBy)
		}

		fresh := &article{AuthorID: &author, Title: "Hello", Published: true, CreatedAt: when}
		if db.Dialect() == Postgres {
			f.answer([]string{"id"}, []driver.Value{int64(41)})
		}
		if err := repo.Insert(ctx, fresh); err != nil {
			t.Fatal(err)
		}
		if f.last() != tt.insert {
			t.Errorf("%s insert:\n got %s\nwant %s", db.Dialect(), f.last(), tt.insert)
		}
		wantID := int64(7) // LastInsertId of the fake
		if db.Dialect() == Postgres {
			wantID = 41 // RETURNING
		}
		if fresh.ID != wantID {
			t.Errorf("%s: generated id = %d, want %d", db.Dialect(), fresh.ID, wantID)
		}

		fresh.ID = 9
		if err := repo.Update(ctx, fresh); err != nil {
			t.Fatal(err)
		}
		if f.last() != tt.update {
			t.Errorf("%s update:\n got %s\nwant %s", db.Dialect(), f.last(), tt.update)
		}
		if err := repo.Delete(ctx, fresh); err != nil {
			t.Fatal(err)
		}
		if f.last() != tt.del {
			t.Errorf("%s delete:\n got %s\nwant %s", db.Dialect(), f.last(), tt.del)
		}
		f.answer([]string{"count"}, []driver.Value{int64(4)})
		if n, err := repo.Count(ctx, Criteria{"published": false}); err != nil || n != 4 {
			t.Fatalf("Count = %d, %v", n, err)
		}
		if f.last() != tt.count {
			t.Errorf("%s count:\n got %s\nwant %s", db.Dialect(), f.last(), tt.count)
		}

		// No row touched means the entity is gone.
		f.affected = 0
		if err := repo.Update(ctx, fresh); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v", db.Dialect(), err)
		}
		// A driver error is wrapped with the table, not swallowed.
		f.failOn = "DELETE"
		if err := repo.Delete(ctx, fresh); err == nil || !strings.Contains(err.Error(), "cannot delete from posts") {
			t.Errorf("%s: err = %v", db.Dialect(), err)
		}
	}

	// An entity with only a generated key.
	type counter struct{ ID int64 }
	for url, want := range map[string]string{
		"sqlite::memory:":                 `INSERT INTO "counters" DEFAULT VALUES`,
		"mysql://app@localhost/shop":      "INSERT INTO `counters` () VALUES ()",
		"postgresql://app@localhost/shop": `INSERT INTO "counters" DEFAULT VALUES RETURNING "id"`,
	} {
		db, f := openFake(t, url)
		if db.Dialect() == Postgres {
			f.answer([]string{"id"}, []driver.Value{int64(1)})
		}
		repo, _ := NewRepository[counter](db, "counters")
		if err := repo.Insert(ctx, &counter{}); err != nil || f.last() != want {
			t.Errorf("%s: %q, %v", url, f.last(), err)
		}
	}
}

func TestTransactionStatementsOnTheFake(t *testing.T) {
	db, f := openFake(t, "sqlite::memory:")
	ctx := context.Background()
	_ = db.Transaction(ctx, func(ctx context.Context) error {
		_, err := db.Exec(ctx, "UPDATE t SET a = ?", 1)
		return err
	})
	boom := errors.New("boom")
	if err := db.Transaction(ctx, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	want := []string{"BEGIN", "UPDATE t SET a = ? [1]", "COMMIT", "BEGIN", "ROLLBACK"}
	if !reflect.DeepEqual(f.log, want) {
		t.Fatalf("log = %q", f.log)
	}
}

func TestTimeScanner(t *testing.T) {
	want := time.Date(2026, 12, 4, 10, 30, 0, 0, time.UTC)
	for _, src := range []any{
		want, "2026-12-04 10:30:00", []byte("2026-12-04T10:30:00Z"), "2026-12-04 11:30:00+01:00",
		"2026-12-04 10:30:00 +0000 UTC", want.Unix(),
	} {
		var got time.Time
		if err := (&timeScanner{target: &got}).Scan(src); err != nil || !got.Equal(want) {
			t.Errorf("Scan(%v) = %v, %v", src, got, err)
		}
	}
	var day time.Time
	if err := (&timeScanner{target: &day}).Scan("2026-12-04"); err != nil || day.Day() != 4 {
		t.Errorf("date: %v, %v", day, err)
	}
	var pointer *time.Time
	if err := (&timeScanner{pointer: &pointer}).Scan(nil); err != nil || pointer != nil {
		t.Errorf("NULL into a pointer: %v, %v", pointer, err)
	}
	if err := (&timeScanner{pointer: &pointer}).Scan(want); err != nil || pointer == nil || !pointer.Equal(want) {
		t.Errorf("pointer: %v, %v", pointer, err)
	}
	var zero time.Time
	if err := (&timeScanner{target: &zero}).Scan("not a date"); err == nil {
		t.Error("garbage must be an error")
	}
	if err := (&timeScanner{target: &zero}).Scan(3.14); err == nil {
		t.Error("an unsupported type must be an error")
	}
}

func TestSplitStatements(t *testing.T) {
	script := `
-- a comment; with a semicolon
CREATE TABLE a (v TEXT DEFAULT 'x;y');
/* block; comment */
INSERT INTO a VALUES ('it''s; fine'), ("quoted;id");

CREATE FUNCTION f() RETURNS trigger AS $body$
BEGIN
  UPDATE a SET v = 'z'; RETURN NEW;
END;
$body$ LANGUAGE plpgsql;
  ;
SELECT 1`
	got := splitStatements(script)
	if len(got) != 4 {
		t.Fatalf("%d statements: %q", len(got), got)
	}
	if !strings.Contains(got[0], "DEFAULT 'x;y'") || !strings.Contains(got[1], `('it''s; fine'), ("quoted;id")`) ||
		!strings.Contains(got[2], "RETURN NEW;\nEND;\n$body$ LANGUAGE plpgsql") || got[3] != "SELECT 1" {
		t.Fatalf("statements: %q", got)
	}
	for _, empty := range []string{"", "  \n", "-- only a comment", "/* x */ ;;"} {
		if got := splitStatements(empty); len(got) != 0 {
			t.Errorf("splitStatements(%q) = %q", empty, got)
		}
	}
	// Unterminated constructs must not panic nor loop.
	for _, odd := range []string{"SELECT 'open", "SELECT 1 /* open", "SELECT $tag$ open", "SELECT $", "SELECT $1; SELECT $2"} {
		_ = splitStatements(odd)
	}
	if got := splitStatements("SELECT $1; SELECT $2"); len(got) != 2 {
		t.Fatalf("positional parameters are not dollar quotes: %q", got)
	}
}

func TestMigrationsFromFS(t *testing.T) {
	file := func(content string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(content)} }
	migrations, err := MigrationsFromFS(fstest.MapFS{
		"20260102000000_add_slug.up.sql":       file("ALTER TABLE posts ADD slug TEXT"),
		"20260101000000_create_posts.up.sql":   file("CREATE TABLE posts (id INTEGER)"),
		"20260101000000_create_posts.down.sql": file("DROP TABLE posts"),
		"migrations.go":                        file("package migrations"),
		"README.md":                            file("notes"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[0].Version != "20260101000000" || migrations[0].Description != "create posts" ||
		migrations[0].Down == nil || migrations[1].Down != nil {
		t.Fatalf("migrations = %+v", migrations)
	}

	for name, tt := range map[string]struct {
		fsys fstest.MapFS
		want string
	}{
		"bad name":      {fstest.MapFS{"create_posts.sql": file("SELECT 1")}, "is not named"},
		"empty":         {fstest.MapFS{"20260101000000_x.up.sql": file("-- nothing")}, "contains no SQL statement"},
		"down only":     {fstest.MapFS{"20260101000000_x.down.sql": file("SELECT 1")}, "no .up.sql"},
		"two ups":       {fstest.MapFS{"20260101000000_a.up.sql": file("SELECT 1"), "20260101000000_b.up.sql": file("SELECT 2")}, "two up migration files"},
		"short version": {fstest.MapFS{"1_x.up.sql": file("SELECT 1")}, "is not named"},
	} {
		if _, err := MigrationsFromFS(tt.fsys); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tt.want)
		}
	}

	db, _ := openFake(t, "sqlite::memory:")
	up := func(context.Context, *DB) error { return nil }
	for name, tt := range map[string]struct {
		migrations []Migration
		want       string
	}{
		"no version": {[]Migration{{Up: up}}, "has no version"},
		"no up":      {[]Migration{{Version: "1"}}, "has no Up step"},
		"duplicate":  {[]Migration{{Version: "1", Up: up}, {Version: "1", Up: up}}, "declared twice"},
	} {
		if _, err := NewMigrator(db, tt.migrations); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
