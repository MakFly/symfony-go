// Package dotenv is the Symfony Go equivalent of the Dotenv component: it
// loads the .env files of a project into the environment of the process.
//
// [BootEnv] applies Symfony's precedence. From lowest to highest:
//
//	.env                 committed defaults
//	.env.local           machine overrides, not committed (ignored when APP_ENV=test)
//	.env.<APP_ENV>       committed, environment specific
//	.env.<APP_ENV>.local machine overrides for that environment
//
// Real environment variables always win over every file: a variable that is
// already defined when the process starts is never overwritten.
//
// The syntax is the one of Symfony's .env files: NAME=value, optional
// "export", # comments, single quotes (literal), double quotes (with \n, \",
// \\ and \$ escapes), and $NAME / ${NAME} / ${NAME:-default} references.
// Command substitution, $(...), is deliberately not supported.
package dotenv

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// trackingVar lists the variables that were set by this package, so that a
// later file (or a second boot in the same process, as tests do) may
// override them while real environment variables stay untouched.
// Symfony uses the same variable name.
const trackingVar = "SYMFONY_DOTENV_VARS"

// FormatError reports a syntax error in a .env file.
type FormatError struct {
	Path    string
	Line    int
	Message string
}

func (e *FormatError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("line %d: %s", e.Line, e.Message)
	}
	return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Message)
}

// Variable is one assignment of a .env file.
type Variable struct {
	Name, Value string
}

// Parse parses the content of a .env file. References are resolved first
// against the variables defined earlier in the same content, then with
// lookup (os.LookupEnv when nil).
func Parse(content string, lookup func(string) (string, bool)) ([]Variable, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	p := &parser{src: content, line: 1, lookup: lookup, values: map[string]string{}}
	return p.parse()
}

type parser struct {
	src    string
	pos    int
	line   int
	lookup func(string) (string, bool)
	values map[string]string
	out    []Variable
}

func (p *parser) errorf(format string, args ...any) error {
	return &FormatError{Line: p.line, Message: fmt.Sprintf(format, args...)}
}

func (p *parser) eof() bool { return p.pos >= len(p.src) }

func (p *parser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *parser) skipSpaces() {
	for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\r') {
		p.pos++
	}
}

func (p *parser) skipLine() {
	for !p.eof() && p.src[p.pos] != '\n' {
		p.pos++
	}
}

func isNameStart(c byte) bool {
	return c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isNameChar(c byte) bool { return isNameStart(c) || (c >= '0' && c <= '9') }

func (p *parser) name() string {
	start := p.pos
	if !p.eof() && isNameStart(p.src[p.pos]) {
		p.pos++
		for !p.eof() && isNameChar(p.src[p.pos]) {
			p.pos++
		}
	}
	return p.src[start:p.pos]
}

func (p *parser) parse() ([]Variable, error) {
	p.src = strings.TrimPrefix(p.src, "\uFEFF")
	for {
		p.skipSpaces()
		if p.eof() {
			return p.out, nil
		}
		switch p.peek() {
		case '\n':
			p.pos++
			p.line++
			continue
		case '#':
			p.skipLine()
			continue
		}
		if strings.HasPrefix(p.src[p.pos:], "export ") || strings.HasPrefix(p.src[p.pos:], "export\t") {
			p.pos += len("export")
			p.skipSpaces()
		}
		name := p.name()
		if name == "" {
			return nil, p.errorf("invalid character in variable name")
		}
		if p.peek() != '=' {
			return nil, p.errorf("missing = in the definition of %q; whitespace is not allowed around the name", name)
		}
		p.pos++
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		p.values[name] = value
		p.out = append(p.out, Variable{Name: name, Value: value})
	}
}

func (p *parser) value() (string, error) {
	if c := p.peek(); c == ' ' || c == '\t' {
		// "NAME= value" is almost always a mistake; Symfony rejects it too.
		rest := p.src[p.pos:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[:i]
		}
		if trimmed := strings.TrimSpace(rest); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			return "", p.errorf("whitespace is not supported before the value")
		}
	}
	var sb strings.Builder
	for !p.eof() {
		switch c := p.peek(); c {
		case '\n':
			return sb.String(), nil
		case '\'':
			p.pos++
			end := strings.IndexByte(p.src[p.pos:], '\'')
			if end < 0 {
				return "", p.errorf("missing closing single quote")
			}
			chunk := p.src[p.pos : p.pos+end]
			p.line += strings.Count(chunk, "\n")
			sb.WriteString(chunk)
			p.pos += end + 1
		case '"':
			p.pos++
			if err := p.doubleQuoted(&sb); err != nil {
				return "", err
			}
		case ' ', '\t', '\r':
			// Whitespace ends an unquoted value; only a comment may follow.
			p.skipSpaces()
			if !p.eof() && p.peek() != '\n' && p.peek() != '#' {
				return "", p.errorf("a value containing spaces must be surrounded by quotes")
			}
			p.skipLine()
			return sb.String(), nil
		case '$':
			if err := p.reference(&sb); err != nil {
				return "", err
			}
		case '\\':
			p.pos++
			if p.eof() || p.peek() == '\n' {
				sb.WriteByte('\\')
				continue
			}
			sb.WriteByte(p.peek())
			p.pos++
		default:
			sb.WriteByte(c)
			p.pos++
		}
	}
	return sb.String(), nil
}

func (p *parser) doubleQuoted(sb *strings.Builder) error {
	start := p.line
	unclosed := func() error {
		// Point at the line where the quote was opened.
		p.line = start
		return p.errorf("missing closing double quote")
	}
	for !p.eof() {
		c := p.peek()
		switch c {
		case '"':
			p.pos++
			return nil
		case '\\':
			p.pos++
			if p.eof() {
				return unclosed()
			}
			switch e := p.peek(); e {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case '"', '\\', '$':
				sb.WriteByte(e)
			default:
				sb.WriteByte('\\')
				sb.WriteByte(e)
			}
			p.pos++
		case '$':
			if err := p.reference(sb); err != nil {
				return err
			}
		default:
			if c == '\n' {
				p.line++
			}
			sb.WriteByte(c)
			p.pos++
		}
	}
	return unclosed()
}

func (p *parser) resolve(name string) (string, bool) {
	if v, ok := p.values[name]; ok {
		return v, true
	}
	return p.lookup(name)
}

// reference expands $NAME, ${NAME}, ${NAME:-default} and ${NAME:=default}.
func (p *parser) reference(sb *strings.Builder) error {
	p.pos++ // $
	if p.peek() == '(' {
		return p.errorf("command substitution $(...) is not supported; escape the dollar sign with a backslash")
	}
	if p.peek() != '{' {
		name := p.name()
		if name == "" {
			sb.WriteByte('$')
			return nil
		}
		v, _ := p.resolve(name)
		sb.WriteString(v)
		return nil
	}
	p.pos++ // {
	name := p.name()
	if name == "" {
		return p.errorf("invalid variable reference")
	}
	value, defined := p.resolve(name)
	if strings.HasPrefix(p.src[p.pos:], ":-") || strings.HasPrefix(p.src[p.pos:], ":=") {
		assign := p.src[p.pos+1] == '='
		p.pos += 2
		end := strings.IndexAny(p.src[p.pos:], "}\n")
		if end < 0 || p.src[p.pos+end] != '}' {
			return p.errorf("unclosed braces on variable expansion")
		}
		def := p.src[p.pos : p.pos+end]
		if strings.ContainsAny(def, `'"{$`) {
			return p.errorf("unsupported character in the default value of %q", name)
		}
		p.pos += end
		if !defined || value == "" {
			value = def
			if assign {
				p.values[name] = def
				p.out = append(p.out, Variable{Name: name, Value: def})
			}
		}
	}
	if p.peek() != '}' {
		return p.errorf("unclosed braces on variable expansion")
	}
	p.pos++
	sb.WriteString(value)
	return nil
}

func tracked() map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Split(os.Getenv(trackingVar), ",") {
		if name != "" {
			set[name] = true
		}
	}
	return set
}

// Protect declares that the given variables now come from the real
// environment, even if a .env file defined them earlier in this process: no
// file will overwrite them any more. The framework uses it for the value of
// the --env option.
func Protect(names ...string) error {
	loaded := tracked()
	for _, name := range names {
		delete(loaded, name)
	}
	return saveTracked(loaded)
}

func saveTracked(loaded map[string]bool) error {
	names := make([]string, 0, len(loaded))
	for name := range loaded {
		names = append(names, name)
	}
	sort.Strings(names)
	return os.Setenv(trackingVar, strings.Join(names, ","))
}

// Load reads the given .env files in order and defines their variables in
// the process environment. A variable that exists in the real environment
// is never overwritten; among files, the later one wins.
func Load(paths ...string) error {
	loaded := tracked()
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read the env file: %w", err)
		}
		vars, err := Parse(string(data), nil)
		if err != nil {
			var fe *FormatError
			if errors.As(err, &fe) {
				fe.Path = path
			}
			return err
		}
		for _, v := range vars {
			if _, exists := os.LookupEnv(v.Name); exists && !loaded[v.Name] {
				continue
			}
			if err := os.Setenv(v.Name, v.Value); err != nil {
				return fmt.Errorf("%s: cannot set %s: %w", path, v.Name, err)
			}
			loaded[v.Name] = true
		}
	}
	return saveTracked(loaded)
}

// BootEnv loads the .env files of the project found in dir with Symfony's
// precedence (see the package documentation) and returns the resulting
// APP_ENV, which defaults to defaultEnv ("dev" when empty). A project
// without any .env file is fine: only the real environment is used.
// Symfony: Dotenv::bootEnv().
func BootEnv(dir, defaultEnv string) (string, error) {
	if defaultEnv == "" {
		defaultEnv = "dev"
	}
	exists := func(name string) (string, bool) {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return path, false
		}
		return path, !info.IsDir()
	}
	if path, ok := exists(".env"); ok {
		if err := Load(path); err != nil {
			return "", err
		}
	} else if _, err := os.Stat(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("cannot read the env file: %w", err)
	}

	env := os.Getenv("APP_ENV")
	if env == "" {
		env = defaultEnv
		if err := os.Setenv("APP_ENV", env); err != nil {
			return "", err
		}
	}
	candidates := []string{".env.local", ".env." + env, ".env." + env + ".local"}
	if env == "test" {
		// Tests must give the same result on every machine.
		candidates = candidates[1:]
	}
	for _, name := range candidates {
		if path, ok := exists(name); ok {
			if err := Load(path); err != nil {
				return "", err
			}
		}
	}
	return env, nil
}
