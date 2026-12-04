package mysqltest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/MakFly/symfony-go/database"
	_ "github.com/go-sql-driver/mysql"
)

type Timestamps struct {
	CreatedAt time.Time
	UpdatedAt *time.Time
}

type Author struct {
	ID   int64
	Name string
}

type Post struct {
	ID        int64
	AuthorID  *int64
	Title     string
	Slug      string
	Views     int
	Rating    float64
	Published bool
	Cover     []byte
	Timestamps
	Draft string `db:"-"`
}

type Token struct {
	Key   string `db:"key,pk"`
	Label string
}

var schema = fstest.MapFS{
	"20260101000000_create_authors.up.sql":   {Data: []byte("CREATE TABLE authors (id BIGINT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(190) NOT NULL UNIQUE);")},
	"20260101000000_create_authors.down.sql": {Data: []byte("DROP TABLE authors;")},
	"20260102000000_create_posts.up.sql": {Data: []byte(`
-- posts; a semicolon in a comment must not split the statement
CREATE TABLE posts (
    id BIGINT AUTO_INCREMENT PRIMARY KEY,
    author_id BIGINT NULL,
    title VARCHAR(255) NOT NULL DEFAULT 'a ; in a string',
    slug VARCHAR(140) NOT NULL UNIQUE,
    views INT NOT NULL DEFAULT 0,
    rating DOUBLE NOT NULL DEFAULT 0,
    published BOOLEAN NOT NULL DEFAULT FALSE,
    cover BLOB,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NULL,
    CONSTRAINT posts_author FOREIGN KEY (author_id) REFERENCES authors (id)
);
CREATE INDEX posts_published ON posts (published);
` + "CREATE TABLE tokens (`key` VARCHAR(190) PRIMARY KEY, label VARCHAR(255) NOT NULL);")},
	"20260102000000_create_posts.down.sql": {Data: []byte("DROP TABLE tokens; DROP TABLE posts;")},
}

// open returns a connection to a database created for this test alone, and
// dropped when it ends: tests never see each other's rows, and a failed test
// leaves nothing behind on the server.
func open(t *testing.T) *database.DB {
	t.Helper()
	adminURL := os.Getenv("TEST_MYSQL_URL")
	if adminURL == "" {
		if os.Getenv("REQUIRE_MYSQL") != "" {
			t.Fatal("REQUIRE_MYSQL is set but TEST_MYSQL_URL is not: these tests would silently not run")
		}
		t.Skip("TEST_MYSQL_URL is not set: no MySQL server to test against")
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("TEST_MYSQL_URL is not a URL") // never echo it: it holds a password
	}
	admin, err := database.Open(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })

	suffix := make([]byte, 6)
	rand.Read(suffix)
	name := "sfgo_test_" + hex.EncodeToString(suffix)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, "CREATE DATABASE `"+name+"`"); err != nil {
		t.Fatalf("cannot create the test database (is the server up, may this user create databases?): %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS `"+name+"`"); err != nil {
			t.Errorf("cannot drop the test database %s: %v", name, err)
		}
	})

	u.Path = "/" + name
	db, err := database.Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the DROP above, so it runs before it.
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if db.Dialect() != database.MySQL {
		t.Fatalf("dialect = %v", db.Dialect())
	}
	return db
}

func migrate(t *testing.T, db *database.DB) *database.Migrator {
	t.Helper()
	migrations, err := database.MigrationsFromFS(schema)
	if err != nil {
		t.Fatal(err)
	}
	migrator, err := database.NewMigrator(db, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	return migrator
}

func repo[T any](t *testing.T, db *database.DB, table string) *database.Repository[T] {
	t.Helper()
	r, err := database.NewRepository[T](db, table)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMigrations(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	migrator := migrate(t, db)

	// Applying again does nothing.
	if applied, err := migrator.Up(ctx); err != nil || len(applied) != 0 {
		t.Fatalf("second Up = %v, %v", applied, err)
	}
	statuses, err := migrator.Status(ctx)
	if err != nil || len(statuses) != 2 || !statuses[0].Applied || statuses[0].Description != "create authors" || statuses[1].AppliedAt.IsZero() {
		t.Fatalf("Status = %+v, %v", statuses, err)
	}

	// Revert the last one, then re-apply.
	reverted, err := migrator.Down(ctx, 1)
	if err != nil || len(reverted) != 1 || reverted[0] != "20260102000000" {
		t.Fatalf("Down = %v, %v", reverted, err)
	}
	if pending, _ := migrator.Pending(ctx); len(pending) != 1 {
		t.Fatalf("pending = %v", pending)
	}
	if _, err := db.Exec(ctx, "SELECT 1 FROM posts"); err == nil {
		t.Fatal("posts must be gone after Down")
	}
	if applied, err := migrator.Up(ctx); err != nil || len(applied) != 1 {
		t.Fatalf("Up = %v, %v", applied, err)
	}
}

func TestFailingMigrationIsNotRecordedButItsDDLStays(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	migrations := []database.Migration{
		{Version: "1", Up: database.SQL("CREATE TABLE a (id INTEGER)")},
		{Version: "2", Description: "half broken", Up: database.SQL("CREATE TABLE b (id INTEGER); INSERT INTO missing VALUES (1)")},
		{Version: "3", Up: database.SQL("CREATE TABLE c (id INTEGER)")},
	}
	migrator, err := database.NewMigrator(db, migrations)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := migrator.Up(ctx)
	if err == nil || !strings.Contains(err.Error(), "migration 2 failed") || !strings.Contains(err.Error(), "INSERT INTO missing") {
		t.Fatalf("err = %v", err)
	}
	if len(applied) != 1 || applied[0] != "1" {
		t.Fatalf("applied = %v", applied)
	}
	// The failed migration is not recorded and the next one did not run…
	if pending, _ := migrator.Pending(ctx); strings.Join(pending, ",") != "2,3" {
		t.Fatalf("pending = %v", pending)
	}
	if _, err := db.Exec(ctx, "SELECT 1 FROM c"); err == nil {
		t.Error("table c must not exist")
	}
	// …but MySQL commits each DDL statement at once: what the failed
	// migration created before failing is still there, as documented. The
	// error must say so, since running Up again cannot work as is.
	if _, err := db.Exec(ctx, "SELECT 1 FROM b"); err != nil {
		t.Fatalf("this test documents that table b stays on MySQL: %v", err)
	}
	if !strings.Contains(err.Error(), "partially applied") {
		t.Errorf("the error must warn that the migration may be partially applied: %v", err)
	}
	if _, err := migrator.Up(ctx); err == nil || !strings.Contains(err.Error(), "migration 2 failed") {
		t.Fatalf("second Up = %v", err)
	}
}

func TestConcurrentMigratorsDoNotCorruptTheSchema(t *testing.T) {
	// Several instances starting at once and all migrating: some may fail,
	// but each version must be applied exactly once and the schema must end
	// up complete.
	db := open(t)
	ctx := context.Background()
	migrations, err := database.MigrationsFromFS(schema)
	if err != nil {
		t.Fatal(err)
	}

	const instances = 6
	var wg sync.WaitGroup
	applied := make(chan []string, instances)
	for range instances {
		wg.Add(1)
		go func() {
			defer wg.Done()
			migrator, err := database.NewMigrator(db, migrations)
			if err != nil {
				t.Error(err)
				return
			}
			done, _ := migrator.Up(ctx) // losing the race is an error, and fine
			applied <- done
		}()
	}
	wg.Wait()
	close(applied)

	times := map[string]int{}
	for done := range applied {
		for _, version := range done {
			times[version]++
		}
	}
	for _, version := range []string{"20260101000000", "20260102000000"} {
		if times[version] > 1 {
			t.Errorf("the migration %s was reported applied %d times", version, times[version])
		}
	}

	// Whatever happened, a later run finishes the job and the schema works.
	migrator, _ := database.NewMigrator(db, migrations)
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatalf("Up after the race: %v", err)
	}
	if pending, err := migrator.Pending(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	if err := repo[Author](t, db, "authors").Insert(ctx, &Author{Name: "after the race"}); err != nil {
		t.Fatal(err)
	}
	if err := repo[Token](t, db, "tokens").Insert(ctx, &Token{Key: "k", Label: "l"}); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryCRUD(t *testing.T) {
	db := open(t)
	migrate(t, db)
	ctx := context.Background()
	authors := repo[Author](t, db, "authors")
	posts := repo[Post](t, db, "posts")

	ada := &Author{Name: "Ada"}
	if err := authors.Save(ctx, ada); err != nil || ada.ID == 0 {
		t.Fatalf("Save = %v, id %d", err, ada.ID)
	}
	paris := time.FixedZone("CET", 3600)
	created := time.Date(2026, 12, 4, 10, 30, 0, 123456000, paris)
	updated := created.Add(time.Hour)
	first := &Post{
		AuthorID: &ada.ID, Title: `O'Brien "quoted" ; DROP TABLE posts; -- $1 ?`, Slug: "first", Views: 7, Rating: 4.5,
		Published: true, Cover: []byte{0, 1, 2, 255}, Timestamps: Timestamps{CreatedAt: created, UpdatedAt: &updated}, Draft: "not stored",
	}
	if err := posts.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := &Post{Title: "Second", Slug: "second", Timestamps: Timestamps{CreatedAt: created.Add(24 * time.Hour)}}
	if err := posts.Insert(ctx, second); err != nil || second.ID != first.ID+1 {
		t.Fatalf("Insert = %v, ids %d %d", err, first.ID, second.ID)
	}

	got, err := posts.Find(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != first.Title || got.Views != 7 || got.Rating != 4.5 || !got.Published || string(got.Cover) != string(first.Cover) || got.Draft != "" {
		t.Fatalf("round trip: %+v", got)
	}
	if got.AuthorID == nil || *got.AuthorID != ada.ID {
		t.Fatalf("author = %v", got.AuthorID)
	}
	// Times keep their instant, down to the microsecond DATETIME(6) stores.
	if !got.CreatedAt.Equal(created) || got.UpdatedAt == nil || !got.UpdatedAt.Equal(updated) {
		t.Fatalf("times: %v %v, want %v %v", got.CreatedAt, got.UpdatedAt, created, updated)
	}
	other, _ := posts.Find(ctx, second.ID)
	if other.AuthorID != nil || other.UpdatedAt != nil || other.Cover != nil || other.Published {
		t.Fatalf("NULL columns must read as zero values: %+v", other)
	}

	if _, err := posts.Find(ctx, 999); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	// Criteria.
	count := func(c database.Criteria) int {
		n, err := posts.Count(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(nil) != 2 || count(database.Criteria{"published": true}) != 1 || count(database.Criteria{"author_id": nil}) != 1 ||
		count(database.Criteria{"slug": []string{"first", "second", "third"}}) != 2 || count(database.Criteria{"slug": []string{}}) != 0 ||
		count(database.Criteria{"published": false, "author_id": nil}) != 1 {
		t.Fatal("criteria")
	}
	// A value is always a parameter, whatever it contains.
	if count(database.Criteria{"slug": "first' OR '1'='1"}) != 0 {
		t.Fatal("a criteria value was interpreted as SQL")
	}
	for _, bad := range []database.Criteria{{"nope": 1}, {"slug = 'x' OR 1=1 --": 1}, {`slug"`: 1}} {
		if _, err := posts.FindBy(ctx, bad); err == nil || !strings.Contains(err.Error(), "has no column") {
			t.Fatalf("criteria %v: err = %v", bad, err)
		}
	}

	// Ordering and paging.
	list, err := posts.FindAll(ctx, database.OrderBy("created_at", database.Desc), database.Limit(1))
	if err != nil || len(list) != 1 || list[0].Slug != "second" {
		t.Fatalf("FindAll = %+v, %v", list, err)
	}
	list, err = posts.FindAll(ctx, database.OrderBy("published", database.Asc), database.OrderBy("id", database.Desc), database.Offset(1))
	if err != nil || len(list) != 1 || list[0].Slug != "first" {
		t.Fatalf("offset = %+v, %v", list, err)
	}
	list, err = posts.FindAll(ctx, database.OrderBy("id", database.Asc), database.Limit(1), database.Offset(1))
	if err != nil || len(list) != 1 || list[0].Slug != "second" {
		t.Fatalf("limit+offset = %+v, %v", list, err)
	}
	one, err := posts.FindOneBy(ctx, database.Criteria{"published": true})
	if err != nil || one.Slug != "first" {
		t.Fatalf("FindOneBy = %+v, %v", one, err)
	}

	// Custom conditions and projections: ? becomes $1, $2…
	list, err = posts.FindWhere(ctx, "views > ? AND title LIKE ? ORDER BY id", 5, "%Brien%")
	if err != nil || len(list) != 1 {
		t.Fatalf("FindWhere = %+v, %v", list, err)
	}
	type stat struct {
		Name  string
		Posts int
	}
	stats, err := database.Select[stat](ctx, db, "SELECT a.name, COUNT(p.id) AS posts FROM authors a LEFT JOIN posts p ON p.author_id = a.id GROUP BY a.name")
	if err != nil || len(stats) != 1 || stats[0].Name != "Ada" || stats[0].Posts != 1 {
		t.Fatalf("Select = %+v, %v", stats, err)
	}

	// Update, including back to NULL.
	got.Title, got.AuthorID, got.UpdatedAt, got.Published = "Renamed", nil, nil, false
	if err := posts.Save(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, _ := posts.Find(ctx, got.ID)
	if again.Title != "Renamed" || again.AuthorID != nil || again.UpdatedAt != nil || again.Published {
		t.Fatalf("update: %+v", again)
	}
	// Saving an unchanged entity is not a missing row.
	if err := posts.Save(ctx, again); err != nil {
		t.Fatalf("no-op save: %v", err)
	}
	if err := posts.Update(ctx, &Post{ID: 999, Slug: "ghost", Timestamps: Timestamps{CreatedAt: created}}); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	// Constraint violations are errors, not silent.
	if err := posts.Insert(ctx, &Post{Slug: "first", Timestamps: Timestamps{CreatedAt: created}}); err == nil {
		t.Fatal("a duplicate slug must fail")
	}
	missing := int64(12345)
	if err := posts.Insert(ctx, &Post{Slug: "orphan", AuthorID: &missing, Timestamps: Timestamps{CreatedAt: created}}); err == nil {
		t.Fatal("a foreign key violation must fail")
	}
	if err := posts.Insert(ctx, &Post{Slug: strings.Repeat("x", 141), Timestamps: Timestamps{CreatedAt: created}}); err == nil {
		t.Fatal("a value too long for its column must fail, not be truncated")
	}
	// The failed inserts consumed nothing visible: the next key follows.
	third := &Post{Slug: "third", Timestamps: Timestamps{CreatedAt: created}}
	if err := posts.Insert(ctx, third); err != nil || third.ID <= second.ID {
		t.Fatalf("Insert after failures = %v, id %d", err, third.ID)
	}

	if err := posts.Delete(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := posts.Delete(ctx, second); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplicationAssignedKey(t *testing.T) {
	db := open(t)
	migrate(t, db)
	ctx := context.Background()
	tokens := repo[Token](t, db, "tokens")

	token := &Token{Key: "abc", Label: "first"}
	if err := tokens.Insert(ctx, token); err != nil {
		t.Fatal(err)
	}
	token.Label = "second"
	if err := tokens.Update(ctx, token); err != nil {
		t.Fatal(err)
	}
	got, err := tokens.Find(ctx, "abc")
	if err != nil || got.Label != "second" {
		t.Fatalf("Find = %+v, %v", got, err)
	}
}

func TestPlaceholdersAndLiterals(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	// A "?" inside a string literal or a quoted identifier is not a
	// placeholder, and "??" is a literal question mark.
	type texts struct {
		Literal string
		Value   string
		Doubled string
	}
	got, err := database.Select[texts](ctx, db, "SELECT 'what?' AS literal, ? AS `value`, CONCAT('a', '??') AS doubled", "x")
	if err != nil || len(got) != 1 || got[0].Literal != "what?" || got[0].Value != "x" || got[0].Doubled != "a??" {
		t.Fatalf("literal = %+v, %v", got, err)
	}
}

func TestTransactions(t *testing.T) {
	db := open(t)
	migrate(t, db)
	ctx := context.Background()
	authors := repo[Author](t, db, "authors")
	count := func() int {
		n, err := authors.Count(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Commit.
	err := db.Transaction(ctx, func(ctx context.Context) error {
		if !db.InTransaction(ctx) {
			t.Error("the context must carry the transaction")
		}
		return authors.Insert(ctx, &Author{Name: "committed"})
	})
	if err != nil || count() != 1 {
		t.Fatalf("commit: %v, %d rows", err, count())
	}

	// Rollback on error: the repository joined the transaction.
	boom := errors.New("boom")
	err = db.Transaction(ctx, func(ctx context.Context) error {
		if err := authors.Insert(ctx, &Author{Name: "rolled back"}); err != nil {
			return err
		}
		if n, _ := authors.Count(ctx, nil); n != 2 {
			t.Errorf("inside the transaction: %d rows", n)
		}
		return boom
	})
	if !errors.Is(err, boom) || count() != 1 {
		t.Fatalf("rollback: %v, %d rows", err, count())
	}

	// Rollback on panic, which keeps propagating.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic must propagate")
			}
		}()
		_ = db.Transaction(ctx, func(ctx context.Context) error {
			_ = authors.Insert(ctx, &Author{Name: "panicked"})
			panic("kaboom")
		})
	}()
	if count() != 1 {
		t.Fatalf("panic: %d rows", count())
	}

	// A failed nested transaction dooms the outer one, even if ignored.
	err = db.Transaction(ctx, func(ctx context.Context) error {
		_ = authors.Insert(ctx, &Author{Name: "outer"})
		_ = db.Transaction(ctx, func(ctx context.Context) error {
			_ = authors.Insert(ctx, &Author{Name: "inner"})
			return boom
		})
		return nil
	})
	if !errors.Is(err, database.ErrRollbackOnly) || count() != 1 {
		t.Fatalf("nested: %v, %d rows", err, count())
	}

	// Unlike PostgreSQL, MySQL keeps a transaction usable after a failed
	// statement: what succeeded before and after it is committed. Code
	// that ignores an error gets exactly that.
	err = db.Transaction(ctx, func(ctx context.Context) error {
		if err := authors.Insert(ctx, &Author{Name: "before the failure"}); err != nil {
			return err
		}
		if err := authors.Insert(ctx, &Author{Name: "committed"}); err == nil {
			t.Error("the duplicate name must fail")
		}
		return nil
	})
	if err != nil || count() != 2 {
		t.Fatalf("after an ignored failure: %v, %d rows", err, count())
	}

	// A cancelled context aborts the transaction.
	cancelled, cancel := context.WithCancel(ctx)
	err = db.Transaction(cancelled, func(ctx context.Context) error {
		_ = authors.Insert(ctx, &Author{Name: "cancelled"})
		cancel()
		return nil
	})
	if err == nil || count() != 2 {
		t.Fatalf("cancel: %v, %d rows", err, count())
	}
	// The connection went back to the pool usable.
	if err := authors.Insert(ctx, &Author{Name: "after the cancelled transaction"}); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentWriters(t *testing.T) {
	db := open(t)
	migrate(t, db)
	ctx := context.Background()
	authors := repo[Author](t, db, "authors")

	const writers = 24
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- db.Transaction(ctx, func(ctx context.Context) error {
				if _, err := authors.Count(ctx, nil); err != nil {
					return err
				}
				return authors.Insert(ctx, &Author{Name: "writer " + string(rune('A'+i))})
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a concurrent writer failed: %v", err)
		}
	}
	if n, _ := authors.Count(ctx, nil); n != writers {
		t.Fatalf("%d rows, want %d", n, writers)
	}
}

func TestUnreachableServerIsAnErrorWithoutThePassword(t *testing.T) {
	// No server needed: a closed local port.
	db, err := database.Open("mysql://app:s3cret-p4ss@127.0.0.1:1/app?timeout=2s")
	if err != nil {
		if strings.Contains(err.Error(), "s3cret-p4ss") {
			t.Fatalf("the error shows the password: %v", err)
		}
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = db.Ping(ctx)
	if err == nil {
		t.Fatal("pinging a closed port must fail")
	}
	if strings.Contains(err.Error(), "s3cret-p4ss") {
		t.Fatalf("the error shows the password: %v", err)
	}
}
