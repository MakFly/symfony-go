package database

import (
	"fmt"
	"regexp"
	"strings"
)

// Dialect identifies the SQL flavour of a database.
type Dialect int

const (
	// SQLite is the SQLite dialect.
	SQLite Dialect = iota + 1
	// MySQL is the MySQL and MariaDB dialect.
	MySQL
	// Postgres is the PostgreSQL dialect.
	Postgres
)

// String returns "sqlite", "mysql" or "postgres".
func (d Dialect) String() string {
	switch d {
	case SQLite:
		return "sqlite"
	case MySQL:
		return "mysql"
	case Postgres:
		return "postgres"
	}
	return "unknown"
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkIdentifier refuses anything that is not a plain SQL identifier.
// Table and column names are written into the SQL text, so they must never
// come from user input unchecked.
func checkIdentifier(kind, name string) error {
	if !identifierPattern.MatchString(name) {
		return fmt.Errorf("database: invalid %s name %q: use letters, digits and underscores", kind, name)
	}
	return nil
}

// quote quotes an identifier already validated by checkIdentifier; a table
// may be qualified by a schema ("public.posts").
func (d Dialect) quote(name string) string {
	q := `"`
	if d == MySQL {
		q = "`"
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		parts[i] = q + part + q
	}
	return strings.Join(parts, ".")
}

// rebind rewrites the ? placeholders of a query for the dialect. Question
// marks inside string literals, quoted identifiers and comments are left
// alone, and ?? stands for a literal question mark (PostgreSQL has ?
// operators).
func (d Dialect) rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var sb strings.Builder
	sb.Grow(len(query) + 8)
	n := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			end := closingQuote(query, i)
			sb.WriteString(query[i:end])
			i = end - 1
		case c == '-' && strings.HasPrefix(query[i:], "--"):
			end := strings.IndexByte(query[i:], '\n')
			if end < 0 {
				end = len(query) - i
			}
			sb.WriteString(query[i : i+end])
			i += end - 1
		case c == '/' && strings.HasPrefix(query[i:], "/*"):
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				end = len(query) - i - 2
			} else {
				end += 2
			}
			sb.WriteString(query[i : i+2+end])
			i += 1 + end
		case c == '?':
			if i+1 < len(query) && query[i+1] == '?' {
				sb.WriteByte('?')
				i++
				continue
			}
			n++
			if d == Postgres {
				fmt.Fprintf(&sb, "$%d", n)
			} else {
				sb.WriteByte('?')
			}
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// closingQuote returns the index just after the literal or quoted
// identifier starting at start. A doubled quote is an escaped quote.
func closingQuote(s string, start int) int {
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		if s[i] != quote {
			continue
		}
		if i+1 < len(s) && s[i+1] == quote {
			i++
			continue
		}
		return i + 1
	}
	return len(s)
}

// limitClause returns the LIMIT/OFFSET clause; the numbers are written in
// the SQL text, which is safe for integers.
func (d Dialect) limitClause(limit, offset int) string {
	switch {
	case limit > 0 && offset > 0:
		return fmt.Sprintf(" LIMIT %d OFFSET %d", limit, offset)
	case limit > 0:
		return fmt.Sprintf(" LIMIT %d", limit)
	case offset > 0:
		switch d {
		case Postgres:
			return fmt.Sprintf(" OFFSET %d", offset)
		case MySQL:
			return fmt.Sprintf(" LIMIT 18446744073709551615 OFFSET %d", offset)
		default:
			return fmt.Sprintf(" LIMIT -1 OFFSET %d", offset)
		}
	}
	return ""
}
