// Package routing is the Symfony Go equivalent of the Routing component: it
// maps a request to a route and generates URLs from route names.
//
// Paths use Symfony's syntax:
//
//	/blog/{slug}              a variable, matching [^/]+ by default
//	/blog/{page<\d+>}         inline requirement
//	/blog/{page<\d+>?1}       inline requirement and default value
//	/files/{path<.+>}         a requirement may let a variable span slashes
//
// Trailing variables that have a default value are optional, together with
// the separator in front of them: "/blog/{page?1}" matches both "/blog" and
// "/blog/2", and "/feed.{_format?rss}" matches "/feed" and "/feed.atom".
//
// Requirements are Go (RE2) regular expressions: look-arounds and
// backreferences, available in PCRE, are not supported.
//
// The package does not depend on HTTP types beyond what it needs to describe
// a request; a route's controller is an opaque value handed back on match.
package routing

import (
	"fmt"
	"regexp"
	"strings"
)

// Route describes one route. Build it with [Configurator.Add] or [NewRoute]
// and refine it with the chainable Set methods. Routes must not be modified
// once the [Router] is compiled.
type Route struct {
	Name         string
	Path         string
	Host         string
	Methods      []string // upper-case; empty means any method
	Schemes      []string // lower-case; empty means any scheme
	Requirements map[string]string
	Defaults     map[string]any
	Priority     int
	// Controller is the value to run when the route matches.
	// Symfony: the "_controller" default.
	Controller any

	seq      int
	compiled *compiledRoute
}

var inlineVariable = regexp.MustCompile(`\{(\w+)(<.*?>)?(\?[^}]*)?\}`)

// NewRoute creates a route. Inline requirements and defaults found in path
// are extracted, as Symfony's Route::setPath() does.
func NewRoute(name, path string, controller any) *Route {
	r := &Route{
		Name:         name,
		Requirements: map[string]string{},
		Defaults:     map[string]any{},
		Controller:   controller,
	}
	r.SetPath(path)
	return r
}

// SetPath sets the path pattern. It always starts with a single slash.
func (r *Route) SetPath(path string) *Route {
	path = inlineVariable.ReplaceAllStringFunc(path, func(m string) string {
		sub := inlineVariable.FindStringSubmatch(m)
		name, req, def := sub[1], sub[2], sub[3]
		if req != "" {
			r.Requirements[name] = req[1 : len(req)-1]
		}
		if def != "" {
			if def == "?" {
				r.Defaults[name] = nil
			} else {
				r.Defaults[name] = def[1:]
			}
		}
		return "{" + name + "}"
	})
	r.Path = "/" + strings.TrimLeft(path, "/")
	r.compiled = nil
	return r
}

// SetMethods restricts the route to these HTTP methods. A route allowing GET
// also answers HEAD. Symfony: methods: ['GET', 'POST'].
func (r *Route) SetMethods(methods ...string) *Route {
	r.Methods = r.Methods[:0]
	for _, m := range methods {
		r.Methods = append(r.Methods, strings.ToUpper(m))
	}
	return r
}

// SetRequirement constrains a variable with a regular expression, anchored
// on both sides. Symfony: requirements: ['page' => '\d+'].
func (r *Route) SetRequirement(variable, pattern string) *Route {
	r.Requirements[variable] = pattern
	r.compiled = nil
	return r
}

// SetDefault gives a variable a default value, or attaches an extra
// attribute to the route when no variable has that name.
func (r *Route) SetDefault(name string, value any) *Route {
	r.Defaults[name] = value
	r.compiled = nil
	return r
}

// SetHost restricts the route to a host. The pattern accepts variables:
// "{tenant}.example.com".
func (r *Route) SetHost(host string) *Route {
	r.Host = host
	r.compiled = nil
	return r
}

// SetSchemes restricts the route to these URL schemes ("https"). A request
// using another scheme is redirected to the first one.
func (r *Route) SetSchemes(schemes ...string) *Route {
	r.Schemes = r.Schemes[:0]
	for _, s := range schemes {
		r.Schemes = append(r.Schemes, strings.ToLower(s))
	}
	return r
}

// SetPriority makes the route match before (higher) or after (lower) the
// others, whatever the registration order. Default 0.
func (r *Route) SetPriority(priority int) *Route {
	r.Priority = priority
	return r
}

func (r *Route) allowsMethod(method string) bool {
	if len(r.Methods) == 0 {
		return true
	}
	if method == "HEAD" {
		method = "GET"
	}
	for _, m := range r.Methods {
		if m == method {
			return true
		}
	}
	return false
}

func (r *Route) allowsScheme(scheme string) bool {
	if len(r.Schemes) == 0 {
		return true
	}
	for _, s := range r.Schemes {
		if s == scheme {
			return true
		}
	}
	return false
}

type token struct {
	text     string // static text, for a text token
	variable string // variable name, for a variable token
	prefix   string // separator owned by the variable ("/", "." … or "")
	pattern  string
	optional bool
}

type compiledRoute struct {
	tokens       []token
	regex        *regexp.Regexp
	hostRegex    *regexp.Regexp
	hostTokens   []token
	variables    []string
	hostVars     []string
	staticPrefix string
	static       bool
	requirements map[string]*regexp.Regexp
}

const separators = "/,;.:-_~+*=@|"

var variablePattern = regexp.MustCompile(`\{(\w+)\}`)

func (r *Route) compile() (*compiledRoute, error) {
	if r.compiled != nil {
		return r.compiled, nil
	}
	c := &compiledRoute{requirements: map[string]*regexp.Regexp{}}
	seen := map[string]bool{}

	// Host first, so that a variable used in both is reported.
	if r.Host != "" {
		tokens, err := r.tokenize(r.Host, ".", seen)
		if err != nil {
			return nil, err
		}
		c.hostTokens = tokens
		var sb strings.Builder
		sb.WriteString("(?i)^")
		for _, t := range tokens {
			if t.variable == "" {
				sb.WriteString(regexp.QuoteMeta(t.text))
				continue
			}
			c.hostVars = append(c.hostVars, t.variable)
			sb.WriteString(regexp.QuoteMeta(t.prefix))
			fmt.Fprintf(&sb, "(?P<%s>%s)", t.variable, t.pattern)
		}
		sb.WriteString("$")
		re, err := regexp.Compile(sb.String())
		if err != nil {
			return nil, fmt.Errorf("route %q: invalid host pattern %q: %w", r.Name, r.Host, err)
		}
		c.hostRegex = re
	}

	tokens, err := r.tokenize(r.Path, "/", seen)
	if err != nil {
		return nil, err
	}

	// Trailing variables with a default are optional.
	firstOptional := len(tokens)
	for i := len(tokens) - 1; i >= 0; i-- {
		t := tokens[i]
		if t.variable == "" {
			break
		}
		if _, hasDefault := r.Defaults[t.variable]; !hasDefault {
			break
		}
		tokens[i].optional = true
		firstOptional = i
	}

	var sb strings.Builder
	sb.WriteString("^")
	open := 0
	for i, t := range tokens {
		if t.variable == "" {
			sb.WriteString(regexp.QuoteMeta(t.text))
			continue
		}
		c.variables = append(c.variables, t.variable)
		group := fmt.Sprintf("(?P<%s>%s)", t.variable, t.pattern)
		switch {
		case i < firstOptional:
			sb.WriteString(regexp.QuoteMeta(t.prefix))
			sb.WriteString(group)
		case i == 0:
			// The leading slash of the path is never optional.
			sb.WriteString(regexp.QuoteMeta(t.prefix))
			sb.WriteString("(?:" + group)
			open++
		default:
			sb.WriteString("(?:" + regexp.QuoteMeta(t.prefix) + group)
			open++
		}
	}
	sb.WriteString(strings.Repeat(")?", open))
	sb.WriteString("$")
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return nil, fmt.Errorf("route %q: invalid pattern %q: %w", r.Name, r.Path, err)
	}
	c.tokens = tokens
	c.regex = re
	c.static = len(c.variables) == 0
	if len(tokens) > 0 && tokens[0].variable == "" {
		c.staticPrefix = tokens[0].text
	}

	for name, pattern := range r.Requirements {
		anchored, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil {
			return nil, fmt.Errorf("route %q: invalid requirement for %q: %w", r.Name, name, err)
		}
		c.requirements[name] = anchored
	}
	r.compiled = c
	return c, nil
}

// tokenize splits a pattern into text and variable tokens.
func (r *Route) tokenize(pattern, separator string, seen map[string]bool) ([]token, error) {
	var tokens []token
	pos := 0
	matches := variablePattern.FindAllStringSubmatchIndex(pattern, -1)
	for i, m := range matches {
		name := pattern[m[2]:m[3]]
		if name[0] >= '0' && name[0] <= '9' {
			return nil, fmt.Errorf("route %q: variable name %q cannot start with a digit", r.Name, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("route %q: variable %q is used more than once", r.Name, name)
		}
		seen[name] = true

		text := pattern[pos:m[0]]
		// The separator right before a variable belongs to it, so that it
		// disappears with an optional variable: "/feed.{_format}" matches
		// "/feed". Symfony does the same.
		prefix := ""
		if text != "" && strings.ContainsRune(separators, rune(text[len(text)-1])) {
			prefix = text[len(text)-1:]
			text = text[:len(text)-1]
		}
		if text != "" {
			tokens = append(tokens, token{text: text})
		}

		varPattern, ok := r.Requirements[name]
		if ok {
			if _, err := regexp.Compile(varPattern); err != nil {
				return nil, fmt.Errorf("route %q: invalid requirement for %q: %w", r.Name, name, err)
			}
			varPattern = "(?:" + varPattern + ")"
		} else {
			// By default a variable stops at the separator and at the
			// character that follows it in the pattern ("/{slug}.{_format}").
			excluded := regexp.QuoteMeta(separator)
			end := len(pattern)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			if next := pattern[m[1]:end]; next != "" && strings.ContainsRune(separators, rune(next[0])) && string(next[0]) != separator {
				excluded += `\` + string(next[0])
			}
			varPattern = "[^" + excluded + "]+"
		}
		tokens = append(tokens, token{variable: name, prefix: prefix, pattern: varPattern})
		pos = m[1]
	}
	if rest := pattern[pos:]; rest != "" {
		tokens = append(tokens, token{text: rest})
	}
	return tokens, nil
}
