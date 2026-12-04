package database

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
)

// target is a parsed DATABASE_URL.
type target struct {
	dialect Dialect
	drivers []string // database/sql driver names able to serve it, by preference
	hint    string   // import to suggest when no driver is registered
	memory  bool     // SQLite in-memory database
	path    string   // SQLite file
	raw     *url.URL // server databases
	query   url.Values
}

// symfonyOnly are DATABASE_URL parameters meant for Doctrine, not for the
// driver.
var symfonyOnly = []string{"serverVersion", "charset"}

func parseURL(databaseURL string) (*target, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("database: the database URL is empty; is DATABASE_URL defined?")
	}
	scheme, rest, ok := strings.Cut(databaseURL, ":")
	if !ok {
		return nil, errors.New("database: the database URL has no scheme; expected sqlite:, postgresql:// or mysql://")
	}
	switch strings.ToLower(scheme) {
	case "sqlite", "sqlite3":
		return parseSQLite(rest)
	case "postgres", "postgresql", "pgsql":
		u, err := parseServerURL("postgres:" + rest)
		if err != nil {
			return nil, err
		}
		return &target{dialect: Postgres, drivers: []string{"pgx", "postgres"}, hint: `_ "github.com/jackc/pgx/v5/stdlib"`, raw: u, query: u.Query()}, nil
	case "mysql", "mariadb":
		u, err := parseServerURL("mysql:" + rest)
		if err != nil {
			return nil, err
		}
		return &target{dialect: MySQL, drivers: []string{"mysql"}, hint: `_ "github.com/go-sql-driver/mysql"`, raw: u, query: u.Query()}, nil
	}
	return nil, fmt.Errorf("database: unsupported database scheme %q; expected sqlite, postgresql or mysql", scheme)
}

func parseServerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		// The URL holds a password: never echo it.
		return nil, errors.New("database: the database URL is malformed; expected scheme://user:password@host:port/name")
	}
	if strings.Trim(u.Path, "/") == "" {
		return nil, errors.New("database: the database URL has no database name")
	}
	return u, nil
}

func parseSQLite(rest string) (*target, error) {
	location, rawQuery, _ := strings.Cut(rest, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, errors.New("database: the options of the SQLite URL are malformed")
	}
	// sqlite:var/data.db, sqlite:///var/data.db (Symfony style, relative
	// once %kernel.project_dir% is dropped) and sqlite:////abs/data.db.
	if strings.HasPrefix(location, "///") {
		location = location[3:]
	} else {
		location = strings.TrimPrefix(location, "//")
	}
	t := &target{dialect: SQLite, drivers: []string{"sqlite", "sqlite3"}, hint: `_ "modernc.org/sqlite"`, query: query}
	if location == ":memory:" {
		t.memory = true
		return t, nil
	}
	if location == "" {
		return nil, errors.New("database: the SQLite URL has no file; expected sqlite:var/data.db or sqlite::memory:")
	}
	t.path = filepath.FromSlash(location)
	return t, nil
}

func registered(name string) bool {
	for _, driver := range sql.Drivers() {
		if driver == name {
			return true
		}
	}
	return false
}

// driver picks the database/sql driver to use.
func (t *target) driver(forced string) (string, error) {
	if forced != "" {
		if !registered(forced) {
			return "", fmt.Errorf("database: the driver %q is not registered", forced)
		}
		return forced, nil
	}
	for _, name := range t.drivers {
		if registered(name) {
			return name, nil
		}
	}
	return "", fmt.Errorf("database: no database/sql driver is registered for %s; import one in the application, for instance: import %s", t.dialect, t.hint)
}

// dsn builds the data source name the chosen driver expects.
func (t *target) dsn(driver, baseDir string) string {
	switch t.dialect {
	case SQLite:
		return t.sqliteDSN(driver, baseDir)
	case MySQL:
		return t.mysqlDSN()
	default:
		u := *t.raw
		q := t.query
		for _, name := range symfonyOnly {
			q.Del(name)
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
}

func (t *target) sqliteDSN(driver, baseDir string) string {
	location := ":memory:"
	if !t.memory {
		location = t.path
		if !filepath.IsAbs(location) && baseDir != "" {
			location = filepath.Join(baseDir, location)
		}
		location = filepath.ToSlash(location)
	}
	// Options every application wants: foreign keys enforced, writers
	// waiting for each other instead of failing, transactions taking the
	// write lock up front (no deadlock between two readers upgrading), and
	// WAL so readers do not block the writer.
	var params []string
	if driver == "sqlite3" {
		params = []string{"_foreign_keys=on", "_busy_timeout=5000", "_txlock=immediate"}
		if !t.memory {
			params = append(params, "_journal_mode=WAL")
		}
	} else {
		params = []string{"_pragma=foreign_keys(1)", "_pragma=busy_timeout(5000)", "_txlock=immediate", "_time_format=sqlite"}
		if !t.memory {
			params = append(params, "_pragma=journal_mode(WAL)")
		}
	}
	// An option given in the URL replaces the default of the same name
	// instead of being added to it: with two journal_mode pragmas, every
	// new connection would switch the mode back and forth.
	overridden := map[string]bool{}
	for name, values := range t.query {
		for _, value := range values {
			overridden[optionKey(name, value)] = true
		}
	}
	kept := params[:0]
	for _, param := range params {
		name, value, _ := strings.Cut(param, "=")
		if !overridden[optionKey(name, value)] {
			kept = append(kept, param)
		}
	}
	params = kept

	names := make([]string, 0, len(t.query))
	for name := range t.query {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, value := range t.query[name] {
			params = append(params, name+"="+value)
		}
	}
	return "file:" + location + "?" + strings.Join(params, "&")
}

// optionKey identifies what a DSN option sets: its name, and for a pragma
// the name of the pragma ("_pragma=journal_mode(WAL)" is "_pragma=journal_mode").
func optionKey(name, value string) string {
	if name == "_pragma" {
		pragma, _, _ := strings.Cut(value, "(")
		return name + "=" + strings.ToLower(strings.TrimSpace(pragma))
	}
	return name
}

// mysqlDSN converts the URL to the format of go-sql-driver/mysql:
// user:password@tcp(host:port)/name?options.
func (t *target) mysqlDSN() string {
	var sb strings.Builder
	if t.raw.User != nil {
		sb.WriteString(t.raw.User.Username())
		if password, ok := t.raw.User.Password(); ok {
			sb.WriteString(":" + password)
		}
		sb.WriteString("@")
	}
	host := t.raw.Host
	if t.raw.Port() == "" {
		host += ":3306"
	}
	sb.WriteString("tcp(" + host + ")/" + strings.TrimPrefix(t.raw.Path, "/"))

	q := url.Values{}
	for name, values := range t.query {
		q[name] = values
	}
	q.Del("serverVersion")
	// time.Time columns, and UPDATE reporting the rows matched rather than
	// the rows changed, so that saving an unchanged entity is not mistaken
	// for a missing one.
	if !q.Has("parseTime") {
		q.Set("parseTime", "true")
	}
	if !q.Has("clientFoundRows") {
		q.Set("clientFoundRows", "true")
	}
	sb.WriteString("?" + q.Encode())
	return sb.String()
}
