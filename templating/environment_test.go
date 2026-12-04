package templating

import (
	"errors"
	"html/template"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func files(m map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range m {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

var site = map[string]string{
	"base.html.tmpl": `<html><title>{{ block "title" . }}Welcome{{ end }}</title>` +
		`<body>{{ block "nav" . }}{{ template "_nav.html.tmpl" . }}{{ end }}{{ block "body" . }}{{ end }}</body></html>`,
	"_nav.html.tmpl":         `<nav>{{ .site }}</nav>`,
	"admin/layout.html.tmpl": `{{ extends "base.html.tmpl" }}{{ define "title" }}Admin - {{ block "page" . }}Home{{ end }}{{ end }}`,
	"admin/users.html.tmpl": `
{{- extends "admin/layout.html.tmpl" -}}
ignored text outside blocks
{{ define "page" }}Users{{ end }}
{{ define "body" }}{{ range .users }}{{ template "admin/_user.html.tmpl" dict "user" . "site" $.site }}{{ end }}{{ end }}`,
	"admin/_user.html.tmpl": `<li>{{ .user }}@{{ .site }}</li>`,
	"plain.html.tmpl":       `Hello {{ .name | upper }}{{ .missing }}!`,
	"readme.md":             `not a template`,
}

func TestInheritanceIncludesAndGlobals(t *testing.T) {
	env := New(files(site))
	env.AddGlobal("site", "acme")

	out, err := env.RenderString("admin/users.html.tmpl", map[string]any{"users": []string{"ann", "<bob>"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `<html><title>Admin - Users</title><body><nav>acme</nav><li>ann@acme</li><li>&lt;bob&gt;@acme</li></body></html>`
	if out != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}

	// Two-level template keeps the defaults of the blocks it does not override.
	out, err = env.RenderString("admin/layout.html.tmpl", nil)
	if err != nil || !strings.Contains(out, "<title>Admin - Home</title>") {
		t.Fatalf("got %s, %v", out, err)
	}
	// Data overrides globals; a missing key renders empty rather than "<no value>".
	out, err = env.RenderString("plain.html.tmpl", map[string]any{"name": "wörld"})
	if err != nil || out != "Hello WÖRLD!" {
		t.Fatalf("got %q, %v", out, err)
	}
	var sb strings.Builder
	if err := env.Render(&sb, "_nav.html.tmpl", map[string]any{"site": "override"}); err != nil || sb.String() != "<nav>override</nav>" {
		t.Fatalf("got %q, %v", sb.String(), err)
	}
	if got := env.Templates(); len(got) != 6 {
		t.Fatalf("Templates = %v", got)
	}
	if !env.Exists("plain.html.tmpl") || env.Exists("nope.html.tmpl") || env.Exists("../etc/passwd") || env.Exists("admin") {
		t.Fatal("Exists")
	}
}

func TestErrors(t *testing.T) {
	env := New(files(map[string]string{
		"syntax.html.tmpl":    `{{ if }}`,
		"orphan.html.tmpl":    `{{ extends "missing.html.tmpl" }}`,
		"loop-a.html.tmpl":    `{{ extends "loop-b.html.tmpl" }}`,
		"loop-b.html.tmpl":    `{{ extends "loop-a.html.tmpl" }}`,
		"late.html.tmpl":      `<p>hi</p>{{ extends "syntax.html.tmpl" }}`,
		"runtime.html.tmpl":   `before {{ .user.Name }}`,
		"unknownfn.html.tmpl": `{{ nope 1 }}`,
		"inc.html.tmpl":       `{{ template "_child.html.tmpl" . }}`,
		"_child.html.tmpl":    `{{ extends "syntax.html.tmpl" }}`,
		"ok.html.tmpl":        `ok`,
	}))

	var tplErr *Error
	if _, err := env.RenderString("absent.html.tmpl", nil); !errors.Is(err, ErrNotFound) || !errors.As(err, &tplErr) {
		t.Fatalf("err = %v", err)
	}
	if _, err := env.RenderString("../secret", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("path traversal must be refused: %v", err)
	}
	for name, want := range map[string]string{
		"syntax.html.tmpl":    "missing value for if",
		"orphan.html.tmpl":    `cannot extend "missing.html.tmpl"`,
		"loop-a.html.tmpl":    "circular extends",
		"late.html.tmpl":      "must be the first thing",
		"unknownfn.html.tmpl": `function "nope" not defined`,
		"inc.html.tmpl":       "cannot use extends",
	} {
		_, err := env.RenderString(name, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, want)
		}
	}

	// A failing template writes nothing.
	var sb strings.Builder
	type user struct{}
	err := env.Render(&sb, "runtime.html.tmpl", map[string]any{"user": user{}})
	if err == nil || sb.Len() != 0 {
		t.Fatalf("err = %v, written = %q", err, sb.String())
	}

	if errs := env.Lint(); len(errs) != 7 {
		t.Fatalf("Lint found %d problems: %v", len(errs), errs)
	}
}

func TestDebugReloadsAndProdCaches(t *testing.T) {
	for _, debug := range []bool{true, false} {
		fsys := files(map[string]string{"page.html.tmpl": "v1 {{ dump .x }}"})
		env := New(fsys, WithDebug(debug))
		first, err := env.RenderString("page.html.tmpl", map[string]any{"x": 1})
		if err != nil {
			t.Fatal(err)
		}
		fsys["page.html.tmpl"] = &fstest.MapFile{Data: []byte("v2")}
		second, _ := env.RenderString("page.html.tmpl", nil)
		if debug {
			if second != "v2" || !strings.Contains(first, "sf-dump") {
				t.Fatalf("debug: first=%q second=%q", first, second)
			}
		} else if second != first || strings.Contains(first, "sf-dump") {
			t.Fatalf("prod: first=%q second=%q", first, second)
		}
	}
}

func TestBuiltinsAndCustomFunctions(t *testing.T) {
	when := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	env := New(files(map[string]string{
		"f.html.tmpl": `{{ .empty | default "n/a" }}|{{ .title | default "n/a" | capitalize }}|{{ join ", " .tags }}|` +
			`{{ .when | date "02/01/2006" }}|{{ .nilTime | date "2006" }}|{{ nl2br .text }}|{{ raw .html }}|{{ .html }}|` +
			`<script>var d = {{ json .data }};</script>|{{ shout "x" }}|{{ trim "  y " | lower }}`,
		"bad.html.tmpl": `{{ dict "a" }}`,
	}), WithFunctions(template.FuncMap{"shout": func(s string) string { return strings.ToUpper(s) + "!" }}))

	out, err := env.RenderString("f.html.tmpl", map[string]any{
		"empty": "", "title": "hello", "tags": []int{1, 2}, "when": when, "nilTime": (*time.Time)(nil),
		"text": "a<b\nc", "html": "<b>x</b>", "data": map[string]any{"k": "</script>"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// encoding/json escapes < and > so the value cannot close the script tag.
	lt, gt := "\\u003c", "\\u003e"
	want := `n/a|Hello|1, 2|04/12/2026||a&lt;b<br>` + "\n" + `c|<b>x</b>|&lt;b&gt;x&lt;/b&gt;|<script>var d = {"k":"` + lt + `/script` + gt + `"};</script>|X!|y`
	if out != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
	if _, err := env.RenderString("bad.html.tmpl", nil); err == nil {
		t.Fatal("dict with an odd number of arguments must fail")
	}

	// Functions added later invalidate the cache.
	env.AddFunction("late", func() string { return "late" })
	env2 := New(files(map[string]string{"l.html.tmpl": `{{ late }}`}))
	env2.AddFunction("late", func() string { return "late" })
	if out, err := env2.RenderString("l.html.tmpl", nil); err != nil || out != "late" {
		t.Fatalf("got %q, %v", out, err)
	}
}

func TestNamespaces(t *testing.T) {
	env := New(
		files(map[string]string{"page.html.tmpl": `{{ extends "@Admin/layout.html.tmpl" }}{{ define "body" }}app{{ end }}`}),
		WithNamespace("@Admin", files(map[string]string{
			"layout.html.tmpl":  `[{{ block "body" . }}{{ end }}|{{ template "@Admin/_footer.html.tmpl" . }}]`,
			"_footer.html.tmpl": `footer`,
		})),
	)
	out, err := env.RenderString("page.html.tmpl", nil)
	if err != nil || out != "[app|footer]" {
		t.Fatalf("got %q, %v", out, err)
	}
	if !env.Exists("@Admin/layout.html.tmpl") || env.Exists("@Nope/layout.html.tmpl") || env.Exists("@Admin") || env.Exists("@Admin/../page.html.tmpl") {
		t.Fatal("Exists with namespaces")
	}
	if _, err := env.RenderString("@Nope/x.html.tmpl", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if got := env.Templates(); len(got) != 3 || got[0] != "@Admin/_footer.html.tmpl" {
		t.Fatalf("Templates = %v", got)
	}
	if errs := env.Lint(); len(errs) != 0 {
		t.Fatalf("Lint = %v", errs)
	}
	// A nil main file system is an environment with namespaces only.
	if errs := New(nil).Lint(); len(errs) != 0 || New(nil).Exists("x.html.tmpl") {
		t.Fatalf("nil FS: %v", errs)
	}
}
