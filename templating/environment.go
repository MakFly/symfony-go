// Package templating renders the templates of an application. It plays the
// role Twig plays in Symfony, on top of the standard html/template package:
// the syntax is Go's, the workflow is Twig's.
//
// # Inheritance
//
// A template extends a layout by starting with an extends tag, then
// overrides the blocks the layout declares:
//
//	{{/* templates/base.html.tmpl */}}
//	<title>{{ block "title" . }}Welcome{{ end }}</title>
//	<body>{{ block "body" . }}{{ end }}</body>
//
//	{{/* templates/blog/show.html.tmpl */}}
//	{{ extends "base.html.tmpl" }}
//	{{ define "title" }}{{ .post.Title }}{{ end }}
//	{{ define "body" }}<h1>{{ .post.Title }}</h1>{{ end }}
//
// Layouts can themselves extend another layout. Text outside the blocks of
// an extending template is ignored, as in Twig.
//
// # Includes
//
// Another template file is included with the standard template action; the
// file is loaded on demand:
//
//	{{ template "blog/_comment.html.tmpl" . }}
//
// # Escaping
//
// html/template escapes every value according to its context (HTML, URL,
// JavaScript, CSS), which is Twig's autoescape. The raw function is the
// |raw filter: use it only on content you trust.
package templating

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Environment loads and renders templates. It is safe for concurrent use.
// Symfony: Twig\Environment.
type Environment struct {
	fsys       fs.FS
	namespaces map[string]fs.FS
	debug      bool
	funcs      template.FuncMap

	mu      sync.RWMutex
	globals map[string]any
	cache   map[string]*compiled
}

type compiled struct {
	set  *template.Template
	root string
}

// Option configures an Environment.
type Option func(*Environment)

// WithDebug reloads the templates on every render, so edits show up without
// restarting, and enables the dump function. Symfony: twig.debug.
func WithDebug(debug bool) Option {
	return func(e *Environment) { e.debug = debug }
}

// WithFunctions adds template functions. Symfony: Twig extensions.
func WithFunctions(funcs template.FuncMap) Option {
	return func(e *Environment) {
		for name, fn := range funcs {
			e.funcs[name] = fn
		}
	}
}

// WithNamespace makes the templates of another file system available under
// "@name/": a bundle ships its templates this way, and the application
// refers to them as "@Blog/post.html.tmpl". Symfony: Twig namespaces.
func WithNamespace(name string, fsys fs.FS) Option {
	return func(e *Environment) { e.namespaces[strings.TrimPrefix(name, "@")] = fsys }
}

// New returns an environment loading templates from fsys, whose root is the
// templates directory (os.DirFS("templates") or an embed.FS).
func New(fsys fs.FS, opts ...Option) *Environment {
	e := &Environment{
		fsys:       fsys,
		namespaces: map[string]fs.FS{},
		funcs:      template.FuncMap{},
		globals:    map[string]any{},
		cache:      map[string]*compiled{},
	}
	for name, fn := range builtins() {
		e.funcs[name] = fn
	}
	for _, o := range opts {
		o(e)
	}
	e.funcs["dump"] = e.dump
	return e
}

// AddFunction registers a template function. Functions must be registered
// before the first render: a template calling an unknown function does not
// parse.
func (e *Environment) AddFunction(name string, fn any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.funcs[name] = fn
	e.cache = map[string]*compiled{}
}

// AddGlobal makes a value available to every template under name, unless
// the data passed to Render defines the same key. Symfony: twig.globals.
func (e *Environment) AddGlobal(name string, value any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.globals[name] = value
}

// locate returns the file system and the path of a template name, resolving
// the "@namespace/" prefix.
func (e *Environment) locate(name string) (fs.FS, string, bool) {
	fsys := e.fsys
	if strings.HasPrefix(name, "@") {
		namespace, rest, found := strings.Cut(name[1:], "/")
		fsys = e.namespaces[namespace]
		if !found || fsys == nil {
			return nil, "", false
		}
		name = rest
	}
	if fsys == nil || !fs.ValidPath(name) {
		return nil, "", false
	}
	return fsys, name, true
}

// Exists reports whether a template file exists.
func (e *Environment) Exists(name string) bool {
	fsys, path, ok := e.locate(name)
	if !ok {
		return false
	}
	info, err := fs.Stat(fsys, path)
	return err == nil && !info.IsDir()
}

// Error is returned when a template cannot be loaded, parsed or executed.
type Error struct {
	Template string
	Err      error
}

func (e *Error) Error() string {
	return fmt.Sprintf("template %q: %v", e.Template, e.Err)
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// ErrNotFound is wrapped by the error returned for a missing template.
var ErrNotFound = errors.New("template not found")

// Render executes the template name with data and writes the result to w.
// Nothing is written when the template fails, so a failure can still be
// turned into a proper error page.
func (e *Environment) Render(w io.Writer, name string, data map[string]any) error {
	out, err := e.RenderString(name, data)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, out)
	return err
}

// RenderString executes the template name with data and returns the result.
// Symfony: Environment::render().
func (e *Environment) RenderString(name string, data map[string]any) (string, error) {
	c, err := e.load(name)
	if err != nil {
		return "", err
	}
	e.mu.RLock()
	vars := make(map[string]any, len(e.globals)+len(data))
	for k, v := range e.globals {
		vars[k] = v
	}
	e.mu.RUnlock()
	for k, v := range data {
		vars[k] = v
	}
	var buf bytes.Buffer
	if err := c.set.ExecuteTemplate(&buf, c.root, vars); err != nil {
		return "", &Error{Template: name, Err: err}
	}
	return buf.String(), nil
}

// Lint parses every template found in the file system and returns the
// problems found, without rendering anything. Symfony: lint:twig.
func (e *Environment) Lint() []error {
	names, errs := e.walk()
	for _, name := range names {
		if _, err := e.compile(name); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// Templates lists the template files, those of the namespaces included,
// sorted.
func (e *Environment) Templates() []string {
	names, _ := e.walk()
	return names
}

func (e *Environment) walk() ([]string, []error) {
	var names []string
	var errs []error
	visit := func(prefix string, fsys fs.FS) {
		if fsys == nil {
			return
		}
		_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				// A missing templates directory simply has no templates.
				if !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
				return nil
			}
			if !d.IsDir() && isTemplate(path) {
				names = append(names, prefix+path)
			}
			return nil
		})
	}
	visit("", e.fsys)
	for namespace, fsys := range e.namespaces {
		visit("@"+namespace+"/", fsys)
	}
	sort.Strings(names)
	return names, errs
}

func isTemplate(path string) bool {
	return strings.HasSuffix(path, ".tmpl") || strings.HasSuffix(path, ".gohtml")
}

func (e *Environment) load(name string) (*compiled, error) {
	if !e.debug {
		e.mu.RLock()
		c := e.cache[name]
		e.mu.RUnlock()
		if c != nil {
			return c, nil
		}
	}
	c, err := e.compile(name)
	if err != nil {
		return nil, err
	}
	if !e.debug {
		e.mu.Lock()
		e.cache[name] = c
		e.mu.Unlock()
	}
	return c, nil
}

var (
	extendsTag  = regexp.MustCompile(`^\s*\{\{-?\s*extends\s+"([^"]+)"\s*-?\}\}`)
	includeCall = regexp.MustCompile(`\{\{-?\s*(?:template|block)\s+"([^"]+)"`)
)

// compile builds the template set for name: its chain of layouts, parsed
// from the outermost one so that each level overrides the blocks of its
// parent, plus every file included along the way.
func (e *Environment) compile(name string) (*compiled, error) {
	type source struct {
		name, text string
	}
	var chain []source
	seen := map[string]bool{}
	current := name
	for {
		if seen[current] {
			return nil, &Error{Template: name, Err: fmt.Errorf("circular extends through %q", current)}
		}
		seen[current] = true
		text, err := e.read(current)
		if err != nil {
			if current != name {
				err = fmt.Errorf("cannot extend %q: %w", current, err)
			}
			return nil, &Error{Template: name, Err: err}
		}
		parent := ""
		if m := extendsTag.FindStringSubmatch(text); m != nil {
			parent = m[1]
			text = text[len(m[0]):]
		}
		chain = append(chain, source{current, text})
		if parent == "" {
			break
		}
		current = parent
	}

	e.mu.RLock()
	funcs := make(template.FuncMap, len(e.funcs))
	for k, v := range e.funcs {
		funcs[k] = v
	}
	e.mu.RUnlock()

	root := chain[len(chain)-1].name
	set := template.New(root).Funcs(funcs).Option("missingkey=zero")
	loaded := map[string]bool{}
	for _, s := range chain {
		loaded[s.name] = true
	}

	var parse func(templateName, text string) error
	parse = func(templateName, text string) error {
		// set.New(root) would replace and detach the set itself.
		target := set
		if templateName != root {
			target = set.New(templateName)
		}
		if _, err := target.Parse(text); err != nil {
			return &Error{Template: templateName, Err: cleanParseError(err)}
		}
		// Load the files this template includes.
		for _, m := range includeCall.FindAllStringSubmatch(text, -1) {
			included := m[1]
			if loaded[included] || !isTemplate(included) || !e.Exists(included) {
				continue
			}
			loaded[included] = true
			includedText, err := e.read(included)
			if err != nil {
				return &Error{Template: templateName, Err: err}
			}
			if extendsTag.MatchString(includedText) {
				return &Error{Template: included, Err: errors.New("an included template cannot use extends")}
			}
			if err := parse(included, includedText); err != nil {
				return err
			}
		}
		return nil
	}
	for i := len(chain) - 1; i >= 0; i-- {
		if err := parse(chain[i].name, chain[i].text); err != nil {
			return nil, err
		}
	}
	return &compiled{set: set, root: root}, nil
}

func (e *Environment) read(name string) (string, error) {
	fsys, path, ok := e.locate(name)
	if !ok {
		return "", fmt.Errorf("%w: %q is not a valid template name", ErrNotFound, name)
	}
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %q", ErrNotFound, name)
		}
		return "", err
	}
	return string(data), nil
}

func cleanParseError(err error) error {
	return errors.New(strings.TrimPrefix(err.Error(), "template: "))
}

func (e *Environment) dump(values ...any) template.HTML {
	if !e.debug {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(`<pre class="sf-dump" style="background:#18171b;color:#56db3a;padding:8px 12px;font:12px/1.5 ui-monospace,Menlo,monospace;overflow:auto;border-radius:4px">`)
	for i, v := range values {
		if i > 0 {
			sb.WriteString("\n")
		}
		formatted, err := json.MarshalIndent(v, "", "  ")
		if err != nil || string(formatted) == "{}" {
			formatted = []byte(fmt.Sprintf("%#v", v))
		}
		sb.WriteString(template.HTMLEscapeString(fmt.Sprintf("%T ", v) + string(formatted)))
	}
	sb.WriteString("</pre>")
	return template.HTML(sb.String())
}

func builtins() template.FuncMap {
	return template.FuncMap{
		// extends is consumed before parsing; reaching this function means
		// the tag is not the first thing in the file.
		"extends": func(string) (string, error) {
			return "", errors.New(`the extends tag must be the first thing in the template`)
		},
		"upper": strings.ToUpper,
		"lower": strings.ToLower,
		"trim":  strings.TrimSpace,
		"capitalize": func(s string) string {
			if s == "" {
				return s
			}
			r := []rune(s)
			return strings.ToUpper(string(r[0])) + string(r[1:])
		},
		// default returns the fallback when the value is empty:
		// {{ .title | default "Untitled" }}
		"default": func(fallback, value any) any {
			if value == nil {
				return fallback
			}
			if v := reflect.ValueOf(value); v.IsZero() {
				return fallback
			}
			return value
		},
		"join": func(sep string, items any) (string, error) {
			v := reflect.ValueOf(items)
			if !v.IsValid() {
				return "", nil
			}
			if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
				return "", fmt.Errorf("join expects a list, got %T", items)
			}
			parts := make([]string, v.Len())
			for i := range parts {
				parts[i] = fmt.Sprint(v.Index(i).Interface())
			}
			return strings.Join(parts, sep), nil
		},
		// date formats a time with a Go layout: {{ .post.PublishedAt | date "02/01/2006" }}
		"date": func(layout string, t any) (string, error) {
			switch v := t.(type) {
			case time.Time:
				if v.IsZero() {
					return "", nil
				}
				return v.Format(layout), nil
			case *time.Time:
				if v == nil || v.IsZero() {
					return "", nil
				}
				return v.Format(layout), nil
			case nil:
				return "", nil
			}
			return "", fmt.Errorf("date expects a time.Time, got %T", t)
		},
		"nl2br": func(s string) template.HTML {
			return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(s), "\n", "<br>\n"))
		},
		// raw marks a string as safe HTML. Never use it on user input.
		"raw": func(s string) template.HTML { return template.HTML(s) },
		"json": func(v any) (template.JS, error) {
			data, err := json.Marshal(v)
			if err != nil {
				return "", err
			}
			return template.JS(data), nil
		},
		// dict builds a map to pass several values to an included template:
		// {{ template "_card.html.tmpl" dict "post" .post "compact" true }}
		"dict": func(pairs ...any) (map[string]any, error) {
			if len(pairs)%2 != 0 {
				return nil, errors.New("dict expects an even number of arguments (key, value, ...)")
			}
			out := make(map[string]any, len(pairs)/2)
			for i := 0; i < len(pairs); i += 2 {
				key, ok := pairs[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict keys must be strings, got %T", pairs[i])
				}
				out[key] = pairs[i+1]
			}
			return out, nil
		},
	}
}
