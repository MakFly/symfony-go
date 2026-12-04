package sqlitetest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/MakFly/symfony-go/database"
	_ "modernc.org/sqlite"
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
	"20260101000000_create_authors.up.sql":   {Data: []byte(`CREATE TABLE authors (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE);`)},
	"20260101000000_create_authors.down.sql": {Data: []byte(`DROP TABLE authors;`)},
	"20260102000000_create_posts.up.sql": {Data: []byte(`
-- posts; a semicolon in a comment must not split the statement
CREATE TABLE posts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    author_id INTEGER REFERENCES authors (id),
    title TEXT NOT NULL DEFAULT 'a ; in a string',
    slug TEXT NOT NULL UNIQUE,
    views INTEGER NOT NULL DEFAULT 0,
    rating REAL NOT NULL DEFAULT 0,
    published BOOLEAN NOT NULL DEFAULT 0,
    cover BLOB,
    created_at DATETIME NOT NULL,
    updated_at DATETIME
);
CREATE INDEX posts_published ON posts (published);
CREATE TABLE tokens ("key" TEXT PRIMARY KEY, label TEXT NOT NULL);`)},
	"20260102000000_create_posts.down.sql": {Data: []byte(`DROP TABLE tokens; DROP TABLE posts;`)},
}

func open(t *testing.T, url string) *database.DB {
	t.Helper()
	db, err := database.Open(url, database.WithBaseDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(context.Background()); err != nil {
		t.Fatal(err)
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

func TestFileDatabaseIsCreatedWithSafeDefaults(t *testing.T) {
	dir := t.TempDir()
	db, err := database.Open("sqlite:var/data/app.db", database.WithBaseDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "var", "data", "app.db")); err != nil {
		t.Fatalf("the database file must be created in the project: %v", err)
	}
	pragma := func(name string) string {
		rows, err := db.Query(ctx, "PRAGMA "+name)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var value string
		if rows.Next() {
			if err := rows.Scan(&value); err != nil {
				t.Fatal(err)
			}
		}
		return value
	}
	if got := pragma("foreign_keys"); got != "1" {
		t.Errorf("foreign_keys = %q", got)
	}
	if got := pragma("journal_mode"); got != "wal" {
		t.Errorf("journal_mode = %q", got)
	}
	if db.Dialect() != database.SQLite {
		t.Errorf("dialect = %s", db.Dialect())
	}
}

func TestMigrations(t *testing.T) {
	db := open(t, "sqlite:app.db")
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
	if _, err := migrator.Down(ctx, 0); err == nil {
		t.Fatal("Down(0) must be an error")
	}
}

func TestFailingMigrationLeavesNoTrace(t *testing.T) {
	db := open(t, "sqlite:app.db")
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
	// The first statement of the failed migration was rolled back with it,
	// and the following migration did not run.
	for _, table := range []string{"b", "c"} {
		if _, err := db.Exec(ctx, "SELECT 1 FROM "+table); err == nil {
			t.Errorf("table %s must not exist", table)
		}
	}
	if pending, _ := migrator.Pending(ctx); strings.Join(pending, ",") != "2,3" {
		t.Fatalf("pending = %v", pending)
	}

	// An old binary must not migrate a newer database.
	older, _ := database.NewMigrator(db, nil)
	if _, err := older.Up(ctx); err == nil || !strings.Contains(err.Error(), "unknown to this build") {
		t.Fatalf("err = %v", err)
	}
	// A migration without Down cannot be reverted, and stays applied.
	if _, err := migrator.Down(ctx, 1); err == nil || !strings.Contains(err.Error(), "no Down step") {
		t.Fatalf("err = %v", err)
	}
	if _, err := db.Exec(ctx, "SELECT 1 FROM a"); err != nil {
		t.Fatalf("table a must still exist: %v", err)
	}
}

func TestRepositoryCRUD(t *testing.T) {
	db := open(t, "sqlite:app.db")
	migrate(t, db)
	ctx := context.Background()
	authors := repo[Author](t, db, "authors")
	posts := repo[Post](t, db, "posts")

	ada := &Author{Name: "Ada"}
	if err := authors.Save(ctx, ada); err != nil || ada.ID == 0 {
		t.Fatalf("Save = %v, id %d", err, ada.ID)
	}
	paris := time.FixedZone("CET", 3600)
	created := time.Date(2026, 12, 4, 10, 30, 0, 123000000, paris)
	updated := created.Add(time.Hour)
	first := &Post{
		AuthorID: &ada.ID, Title: `O'Brien "quoted" ; DROP TABLE posts; --`, Slug: "first", Views: 7, Rating: 4.5,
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
	// Times keep their instant, sub-second precision included.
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
	list, _ = posts.FindAll(ctx, database.OrderBy("published", database.Asc), database.OrderBy("id", database.Desc), database.Offset(1))
	if len(list) != 1 || list[0].Slug != "first" {
		t.Fatalf("offset = %+v", list)
	}
	for _, opts := range [][]database.FindOption{{database.OrderBy("nope", database.Asc)}, {database.OrderBy("id", "DESC; DROP TABLE posts")}, {database.Limit(-1)}, {database.Offset(-1)}} {
		if _, err := posts.FindAll(ctx, opts...); err == nil {
			t.Fatal("an invalid option must be an error")
		}
	}
	one, err := posts.FindOneBy(ctx, database.Criteria{"published": true})
	if err != nil || one.Slug != "first" {
		t.Fatalf("FindOneBy = %+v, %v", one, err)
	}

	// Custom conditions and projections.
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
	if _, err := database.Select[stat](ctx, db, "SELECT name, id FROM authors"); err == nil || !strings.Contains(err.Error(), `column "id"`) {
		t.Fatalf("err = %v", err)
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
		t.Fatal("a foreign key violation must fail: are foreign keys enabled?")
	}

	if err := posts.Delete(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := posts.Delete(ctx, second); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if err := posts.Save(ctx, nil); err == nil {
		t.Fatal("saving nil must be an error")
	}
}

func TestApplicationAssignedKey(t *testing.T) {
	db := open(t, "sqlite::memory:")
	migrate(t, db)
	ctx := context.Background()
	tokens := repo[Token](t, db, "tokens")

	if err := tokens.Save(ctx, &Token{Key: "abc", Label: "x"}); err == nil || !strings.Contains(err.Error(), "Insert or Update") {
		t.Fatalf("err = %v", err)
	}
	token := &Token{Key: "abc", Label: "first"}
	if err := tokens.Insert(ctx, token); err != nil {
		t.Fatal(err)
	}
	token.Label = "second"
	if err := tokens.Update(ctx, token); err != nil {
		t.Fatal(err)
	}
	// The in-memory database is one database across calls.
	got, err := tokens.Find(ctx, "abc")
	if err != nil || got.Label != "second" {
		t.Fatalf("Find = %+v, %v", got, err)
	}
}

func TestTransactions(t *testing.T) {
	db := open(t, "sqlite:app.db")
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
	// A successful nested transaction is part of the outer one.
	err = db.Transaction(ctx, func(ctx context.Context) error {
		return db.Transaction(ctx, func(ctx context.Context) error {
			return authors.Insert(ctx, &Author{Name: "nested ok"})
		})
	})
	if err != nil || count() != 2 {
		t.Fatalf("nested ok: %v, %d rows", err, count())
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
}

func TestConcurrentWriters(t *testing.T) {
	db := open(t, "sqlite:app.db")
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
			// Read then write in a transaction: the pattern that deadlocks
			// SQLite when transactions start in deferred mode.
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
