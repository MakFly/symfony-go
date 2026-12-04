package database

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Migration is one versioned change of the schema.
// Symfony: a Doctrine migration class with up() and down().
type Migration struct {
	// Version orders the migrations: use a timestamp, "20261204103000".
	Version string
	// Description says what the migration does, for the status command.
	Description string
	// Up applies the change. It runs in a transaction carried by ctx.
	Up func(ctx context.Context, db *DB) error
	// Down reverts the change. It may be nil for an irreversible migration.
	Down func(ctx context.Context, db *DB) error
}

// SQL returns a migration step executing the statements of script, which
// are separated by semicolons.
func SQL(script string) func(ctx context.Context, db *DB) error {
	return func(ctx context.Context, db *DB) error {
		statements := splitStatements(script)
		if len(statements) == 0 {
			return errors.New("the migration contains no SQL statement")
		}
		for _, statement := range statements {
			// Run as is: a migration is DDL written for one database, and
			// may legitimately contain question marks.
			if _, err := db.executor(ctx).ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("%w\n  while executing: %s", err, firstLine(statement))
			}
		}
		return nil
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

var migrationFile = regexp.MustCompile(`^([0-9]{8,})_?([A-Za-z0-9_-]*)\.(up|down)\.sql$`)

// MigrationsFromFS loads the migrations of a directory of SQL files named
// <version>_<description>.up.sql, with an optional .down.sql counterpart:
//
//	migrations/20261204103000_create_posts.up.sql
//	migrations/20261204103000_create_posts.down.sql
//
// Embed the directory in the binary (go:embed) so that a deployed
// application carries its migrations. A file with another name is an error
// rather than a migration silently skipped.
func MigrationsFromFS(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("database: cannot list the migrations: %w", err)
	}
	byVersion := map[string]*Migration{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		parts := migrationFile.FindStringSubmatch(name)
		if parts == nil {
			return nil, fmt.Errorf("database: the migration file %q is not named <version>_<description>.up.sql or .down.sql", name)
		}
		content, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("database: cannot read the migration %s: %w", name, err)
		}
		if len(splitStatements(string(content))) == 0 {
			return nil, fmt.Errorf("database: the migration file %q contains no SQL statement", name)
		}
		version, description, direction := parts[1], strings.ReplaceAll(parts[2], "_", " "), parts[3]
		m := byVersion[version]
		if m == nil {
			m = &Migration{Version: version, Description: description}
			byVersion[version] = m
		}
		step := SQL(string(content))
		switch {
		case direction == "up" && m.Up != nil, direction == "down" && m.Down != nil:
			return nil, fmt.Errorf("database: the version %s has two %s migration files", version, direction)
		case direction == "up":
			m.Up, m.Description = step, description
		default:
			m.Down = step
		}
	}
	out := make([]Migration, 0, len(byVersion))
	for version, m := range byVersion {
		if m.Up == nil {
			return nil, fmt.Errorf("database: the version %s has a .down.sql file but no .up.sql", version)
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// MigrationStatus describes one migration for the status command.
type MigrationStatus struct {
	Version     string
	Description string
	Applied     bool
	AppliedAt   time.Time
	// Unknown is true for a version recorded in the database that this
	// build does not contain.
	Unknown bool
}

// Migrator applies migrations and records them in the migration_versions
// table. Symfony: Doctrine Migrations.
//
// Each migration runs in its own transaction together with its record, so
// a failing migration leaves the schema as it was — on SQLite and
// PostgreSQL. MySQL commits implicitly on DDL statements: there, a
// migration failing midway is left partially applied and unrecorded.
//
// Two processes migrating at the same time cannot both apply a version:
// the second one fails on the version record. Still, run migrations from a
// single place (the deploy), not from every instance at start-up.
type Migrator struct {
	db         *DB
	migrations []Migration
	table      string
	now        func() time.Time
}

// NewMigrator returns a migrator for the given migrations, which it sorts
// by version. A duplicated or empty version, or a migration without Up, is
// an error.
func NewMigrator(db *DB, migrations []Migration) (*Migrator, error) {
	sorted := append([]Migration(nil), migrations...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Version < sorted[j].Version })
	for i, m := range sorted {
		if m.Version == "" {
			return nil, errors.New("database: a migration has no version")
		}
		if m.Up == nil {
			return nil, fmt.Errorf("database: the migration %s has no Up step", m.Version)
		}
		if i > 0 && sorted[i-1].Version == m.Version {
			return nil, fmt.Errorf("database: the migration version %s is declared twice", m.Version)
		}
	}
	return &Migrator{db: db, migrations: sorted, table: "migration_versions", now: time.Now}, nil
}

// partialNote warns, on MySQL, that a failed migration is not undone: the
// operator has to know before running it again.
func (m *Migrator) partialNote() string {
	if m.db.dialect == MySQL {
		return " and may be partially applied (MySQL commits each schema change at once): repair the schema by hand before migrating again"
	}
	return ""
}

func (m *Migrator) ensureTable(ctx context.Context) error {
	// Text columns only, so that the same statement works everywhere.
	_, err := m.db.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+m.db.dialect.quote(m.table)+
		" (version VARCHAR(191) NOT NULL PRIMARY KEY, executed_at VARCHAR(40) NOT NULL)")
	if err != nil {
		return fmt.Errorf("database: cannot create the %s table: %w", m.table, err)
	}
	return nil
}

func (m *Migrator) applied(ctx context.Context) (map[string]time.Time, error) {
	if err := m.ensureTable(ctx); err != nil {
		return nil, err
	}
	rows, err := m.db.Query(ctx, "SELECT version, executed_at FROM "+m.db.dialect.quote(m.table))
	if err != nil {
		return nil, fmt.Errorf("database: cannot read the applied migrations: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var version, at string
		if err := rows.Scan(&version, &at); err != nil {
			return nil, err
		}
		executed, _ := time.Parse(time.RFC3339, at)
		out[version] = executed
	}
	return out, rows.Err()
}

// Status lists the migrations of this build and whether each is applied,
// followed by the versions recorded in the database that this build does
// not know.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	applied, err := m.applied(ctx)
	if err != nil {
		return nil, err
	}
	var out []MigrationStatus
	known := map[string]bool{}
	for _, migration := range m.migrations {
		known[migration.Version] = true
		at, ok := applied[migration.Version]
		out = append(out, MigrationStatus{Version: migration.Version, Description: migration.Description, Applied: ok, AppliedAt: at})
	}
	var unknown []string
	for version := range applied {
		if !known[version] {
			unknown = append(unknown, version)
		}
	}
	sort.Strings(unknown)
	for _, version := range unknown {
		out = append(out, MigrationStatus{Version: version, Applied: true, AppliedAt: applied[version], Unknown: true})
	}
	return out, nil
}

// Pending returns the versions that Up would apply.
func (m *Migrator) Pending(ctx context.Context) ([]string, error) {
	statuses, err := m.Status(ctx)
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, status := range statuses {
		if !status.Applied {
			pending = append(pending, status.Version)
		}
	}
	return pending, nil
}

// Up applies the pending migrations in version order and returns the
// versions applied. It stops at the first failure; the migrations applied
// before it stay applied.
//
// It refuses to run when the database records versions this build does not
// contain: that is an old binary facing a newer schema, and migrating from
// it could only do harm.
func (m *Migrator) Up(ctx context.Context) ([]string, error) {
	statuses, err := m.Status(ctx)
	if err != nil {
		return nil, err
	}
	pending := map[string]bool{}
	for _, status := range statuses {
		if status.Unknown {
			return nil, fmt.Errorf("database: the database has the migration %s, unknown to this build; is this binary older than the schema?", status.Version)
		}
		if !status.Applied {
			pending[status.Version] = true
		}
	}
	var done []string
	for _, migration := range m.migrations {
		if !pending[migration.Version] {
			continue
		}
		err := m.db.Transaction(ctx, func(ctx context.Context) error {
			if err := migration.Up(ctx, m.db); err != nil {
				return err
			}
			_, err := m.db.Exec(ctx, "INSERT INTO "+m.db.dialect.quote(m.table)+" (version, executed_at) VALUES (?, ?)",
				migration.Version, m.now().UTC().Format(time.RFC3339))
			return err
		})
		if err != nil {
			return done, fmt.Errorf("database: the migration %s failed%s: %w", migration.Version, m.partialNote(), err)
		}
		done = append(done, migration.Version)
	}
	return done, nil
}

// Down reverts the last applied migrations, most recent first, and returns
// the versions reverted. It fails on a migration without a Down step,
// leaving it applied.
func (m *Migrator) Down(ctx context.Context, steps int) ([]string, error) {
	if steps <= 0 {
		return nil, fmt.Errorf("database: the number of migrations to revert must be positive, got %d", steps)
	}
	applied, err := m.applied(ctx)
	if err != nil {
		return nil, err
	}
	var done []string
	for i := len(m.migrations) - 1; i >= 0 && len(done) < steps; i-- {
		migration := m.migrations[i]
		if _, ok := applied[migration.Version]; !ok {
			continue
		}
		if migration.Down == nil {
			return done, fmt.Errorf("database: the migration %s cannot be reverted: it has no Down step", migration.Version)
		}
		err := m.db.Transaction(ctx, func(ctx context.Context) error {
			if err := migration.Down(ctx, m.db); err != nil {
				return err
			}
			_, err := m.db.Exec(ctx, "DELETE FROM "+m.db.dialect.quote(m.table)+" WHERE version = ?", migration.Version)
			return err
		})
		if err != nil {
			return done, fmt.Errorf("database: reverting the migration %s failed%s: %w", migration.Version, m.partialNote(), err)
		}
		done = append(done, migration.Version)
	}
	return done, nil
}

// splitStatements splits a SQL script on the semicolons that end
// statements, ignoring those inside string literals, quoted identifiers,
// comments and PostgreSQL dollar-quoted bodies. Statements made only of
// comments and whitespace are dropped.
func splitStatements(script string) []string {
	var statements []string
	var current strings.Builder
	meaningful := false
	flush := func() {
		if meaningful {
			statements = append(statements, strings.TrimSpace(current.String()))
		}
		current.Reset()
		meaningful = false
	}
	for i := 0; i < len(script); i++ {
		c := script[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			end := closingQuote(script, i)
			current.WriteString(script[i:end])
			meaningful = true
			i = end - 1
		case c == '-' && strings.HasPrefix(script[i:], "--"):
			end := strings.IndexByte(script[i:], '\n')
			if end < 0 {
				end = len(script) - i
			}
			current.WriteString(script[i : i+end])
			i += end - 1
		case c == '/' && strings.HasPrefix(script[i:], "/*"):
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				end = len(script) - i - 2
			} else {
				end += 2
			}
			current.WriteString(script[i : i+2+end])
			i += 1 + end
		case c == '$':
			if tag := dollarTag(script[i:]); tag != "" {
				end := strings.Index(script[i+len(tag):], tag)
				if end < 0 {
					end = len(script) - i - len(tag)
				} else {
					end += len(tag)
				}
				current.WriteString(script[i : i+len(tag)+end])
				meaningful = true
				i += len(tag) + end - 1
				continue
			}
			current.WriteByte(c)
			meaningful = true
		case c == ';':
			flush()
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				meaningful = true
			}
			current.WriteByte(c)
		}
	}
	flush()
	return statements
}

// dollarTag returns the opening tag of a dollar-quoted string ("$$",
// "$body$") at the start of s, or "".
func dollarTag(s string) string {
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1]
		}
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 1 && c >= '0' && c <= '9')) {
			return ""
		}
	}
	return ""
}
