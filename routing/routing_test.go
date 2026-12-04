package routing

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func newTestRouter(t *testing.T, configure func(r *Configurator[string])) *Router {
	t.Helper()
	collection := NewCollection()
	configure(NewConfigurator[string](collection))
	router, err := NewRouter(collection)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return router
}

func blogRoutes(r *Configurator[string]) {
	r.Get("home", "/", "home")
	blog := r.Group("/blog", "blog_")
	blog.Get("index", "/{page<\\d+>?1}", "blog.index")
	blog.Get("show", "/{slug}", "blog.show")
	blog.Post("comment", "/{slug}/comments", "blog.comment")
	r.Add("feed", "/feed.{_format}", "feed").SetRequirement("_format", "rss|atom").SetDefault("_format", "rss")
	r.Get("files", "/files/{path<.+>}", "files")
	r.Get("about", "/about/", "about")
	r.Add("api_item", "/api/items/{id}", "api.item").SetMethods("GET", "PUT", "DELETE")
	r.Get("secure", "/account", "account").SetSchemes("https")
	r.Get("tenant", "/dashboard", "tenant").SetHost("{tenant}.example.com")
}

func TestMatch(t *testing.T) {
	router := newTestRouter(t, blogRoutes)

	tests := []struct {
		name       string
		ctx        RequestContext
		wantRoute  string
		wantParams map[string]any
		wantRedir  string
	}{
		{"root", RequestContext{Method: "GET", Path: "/"}, "home", map[string]any{}, ""},
		{"empty path is root", RequestContext{Method: "GET", Path: ""}, "home", map[string]any{}, ""},
		{"optional variable absent keeps default", RequestContext{Method: "GET", Path: "/blog"}, "blog_index", map[string]any{"page": "1"}, ""},
		{"optional variable present", RequestContext{Method: "GET", Path: "/blog/3"}, "blog_index", map[string]any{"page": "3"}, ""},
		{"requirement failing falls through to next route", RequestContext{Method: "GET", Path: "/blog/hello-world"}, "blog_show", map[string]any{"slug": "hello-world"}, ""},
		{"HEAD matches GET routes", RequestContext{Method: "HEAD", Path: "/blog/x"}, "blog_show", map[string]any{"slug": "x"}, ""},
		{"lower-case method", RequestContext{Method: "post", Path: "/blog/x/comments"}, "blog_comment", map[string]any{"slug": "x"}, ""},
		{"format stops at the dot", RequestContext{Method: "GET", Path: "/feed.atom"}, "feed", map[string]any{"_format": "atom"}, ""},
		{"optional format absent", RequestContext{Method: "GET", Path: "/feed"}, "feed", map[string]any{"_format": "rss"}, ""},
		{"catch-all spans slashes", RequestContext{Method: "GET", Path: "/files/a/b/c.txt"}, "files", map[string]any{"path": "a/b/c.txt"}, ""},
		{"unicode variable", RequestContext{Method: "GET", Path: "/blog/été"}, "blog_show", map[string]any{"slug": "été"}, ""},
		{"missing trailing slash redirects", RequestContext{Method: "GET", Path: "/about"}, "about", map[string]any{}, "/about/"},
		{"extra trailing slash redirects", RequestContext{Method: "GET", Path: "/blog/x/"}, "blog_show", map[string]any{"slug": "x"}, "/blog/x"},
		{"scheme redirect", RequestContext{Method: "GET", Scheme: "http", Host: "example.com", Path: "/account"}, "secure", map[string]any{}, "https://example.com/account"},
		{"scheme ok", RequestContext{Method: "GET", Scheme: "https", Host: "example.com", Path: "/account"}, "secure", map[string]any{}, ""},
		{"host variable, port ignored", RequestContext{Method: "GET", Host: "Acme.example.com:8000", Path: "/dashboard"}, "tenant", map[string]any{"tenant": "Acme"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := router.Match(tt.ctx)
			if err != nil {
				t.Fatalf("Match: %v", err)
			}
			if m.Route.Name != tt.wantRoute {
				t.Fatalf("route = %q, want %q", m.Route.Name, tt.wantRoute)
			}
			if !reflect.DeepEqual(m.Params, tt.wantParams) {
				t.Fatalf("params = %#v, want %#v", m.Params, tt.wantParams)
			}
			if m.Redirect != tt.wantRedir {
				t.Fatalf("redirect = %q, want %q", m.Redirect, tt.wantRedir)
			}
		})
	}
}

func TestMatchErrors(t *testing.T) {
	router := newTestRouter(t, blogRoutes)

	notFound := []RequestContext{
		{Method: "GET", Path: "/nope"},
		{Method: "GET", Path: "/feed.json"},
		{Method: "GET", Path: "/blog/a/b"},
		{Method: "GET", Host: "example.com", Path: "/dashboard"},
		// No trailing-slash redirect for unsafe methods.
		{Method: "POST", Path: "/blog/x/comments/"},
		{Method: "GET", Path: "/files/"},
	}
	for _, ctx := range notFound {
		if _, err := router.Match(ctx); !errors.Is(err, ErrNotFound) {
			t.Errorf("Match(%+v) err = %v, want ErrNotFound", ctx, err)
		}
	}

	_, err := router.Match(RequestContext{Method: "PATCH", Path: "/api/items/4"})
	var mna *MethodNotAllowedError
	if !errors.As(err, &mna) {
		t.Fatalf("err = %v, want MethodNotAllowedError", err)
	}
	if !reflect.DeepEqual(mna.Allowed, []string{"DELETE", "GET", "PUT"}) {
		t.Fatalf("allowed = %v", mna.Allowed)
	}
	// The path matches two routes with different methods: both are reported.
	_, err = router.Match(RequestContext{Method: "DELETE", Path: "/blog/x/comments"})
	if !errors.As(err, &mna) || !reflect.DeepEqual(mna.Allowed, []string{"POST"}) {
		t.Fatalf("err = %v", err)
	}
}

func TestMatchingOrderAndPriority(t *testing.T) {
	router := newTestRouter(t, func(r *Configurator[string]) {
		r.Get("dynamic", "/posts/{slug}", "dynamic")
		r.Get("static", "/posts/new", "static")
		r.Get("urgent", "/posts/archive", "urgent").SetPriority(10)
	})
	for path, want := range map[string]string{
		"/posts/new":     "dynamic", // registered first wins, like Symfony
		"/posts/archive": "urgent",  // unless a priority says otherwise
	} {
		m, err := router.Match(RequestContext{Method: "GET", Path: path})
		if err != nil || m.Route.Name != want {
			t.Errorf("%s matched %v (err %v), want %s", path, m, err, want)
		}
	}
	if got := router.Routes()[0].Name; got != "urgent" {
		t.Errorf("first route = %s", got)
	}
}

func TestGenerate(t *testing.T) {
	router := newTestRouter(t, blogRoutes)
	router.SetDefaultContext(RequestContext{Scheme: "https", Host: "example.com"})

	tests := []struct {
		name   string
		route  string
		params Params
		ref    ReferenceType
		want   string
	}{
		{"static", "home", nil, AbsolutePath, "/"},
		{"variable", "blog_show", Params{"slug": "hello world/é"}, AbsolutePath, "/blog/hello%20world/%C3%A9"},
		{"default omitted", "blog_index", nil, AbsolutePath, "/blog"},
		{"default given explicitly is omitted too", "blog_index", Params{"page": 1}, AbsolutePath, "/blog"},
		{"optional given", "blog_index", Params{"page": 2}, AbsolutePath, "/blog/2"},
		{"extra params go to the query string", "blog_show", Params{"slug": "a", "utm": "x y", "tags": []string{"go", "php"}}, AbsolutePath, "/blog/a?tags=go&tags=php&utm=x+y"},
		{"fragment", "blog_show", Params{"slug": "a", "_fragment": "comments"}, AbsolutePath, "/blog/a#comments"},
		{"default format omitted with its dot", "feed", nil, AbsolutePath, "/feed"},
		{"format given", "feed", Params{"_format": "atom"}, AbsolutePath, "/feed.atom"},
		{"absolute url", "blog_show", Params{"slug": "a"}, AbsoluteURL, "https://example.com/blog/a"},
		{"network path", "home", nil, NetworkPath, "//example.com/"},
		{"host variable forces a network path", "tenant", Params{"tenant": "acme"}, AbsolutePath, "//acme.example.com/dashboard"},
		{"catch-all keeps slashes", "files", Params{"path": "a/b c.txt"}, AbsolutePath, "/files/a/b%20c.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := router.GenerateFor(RequestContext{Scheme: "https", Host: "example.com"}, tt.route, tt.params, tt.ref)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}

	// A route requiring https generated from an http context becomes absolute.
	got, err := router.GenerateFor(RequestContext{Scheme: "http", Host: "example.com"}, "secure", nil, AbsolutePath)
	if err != nil || got != "https://example.com/account" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, _ := router.GenerateURL("home", nil); got != "https://example.com/" {
		t.Fatalf("GenerateURL = %q", got)
	}
	if got, _ := router.Generate("about", nil); got != "/about/" {
		t.Fatalf("Generate = %q", got)
	}
}

func TestGenerateErrors(t *testing.T) {
	router := newTestRouter(t, blogRoutes)

	var notFound *RouteNotFoundError
	if _, err := router.Generate("nope", nil); !errors.As(err, &notFound) {
		t.Fatalf("err = %v", err)
	}
	var missing *MissingParametersError
	if _, err := router.Generate("blog_show", nil); !errors.As(err, &missing) || !reflect.DeepEqual(missing.Missing, []string{"slug"}) {
		t.Fatalf("err = %v", err)
	}
	var invalid *InvalidParameterError
	if _, err := router.Generate("blog_index", Params{"page": "abc"}); !errors.As(err, &invalid) || invalid.Parameter != "page" {
		t.Fatalf("err = %v", err)
	}
}

func TestGeneratedURLsMatchBack(t *testing.T) {
	router := newTestRouter(t, blogRoutes)
	for route, params := range map[string]Params{
		"blog_show":  {"slug": "a b/c"}, // the slash is kept, so this one must NOT round-trip to blog_show
		"blog_index": {"page": 7},
		"files":      {"path": "dir/file name.txt"},
		"feed":       {"_format": "atom"},
	} {
		u, err := router.Generate(route, params)
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		// Decode as net/http does before matching.
		m, err := router.Match(RequestContext{Method: "GET", Path: decode(t, u)})
		if route == "blog_show" {
			if err == nil && m.Route.Name == "blog_show" {
				t.Errorf("a slug containing a slash must not match blog_show (%s)", u)
			}
			continue
		}
		if err != nil || m.Route.Name != route {
			t.Errorf("%s: generated %s matched %v (%v)", route, u, m, err)
		}
	}
}

func decode(t *testing.T, path string) string {
	t.Helper()
	out := ""
	for i := 0; i < len(path); i++ {
		if path[i] == '%' {
			var b byte
			for _, c := range []byte(path[i+1 : i+3]) {
				b <<= 4
				switch {
				case c >= '0' && c <= '9':
					b |= c - '0'
				case c >= 'A' && c <= 'F':
					b |= c - 'A' + 10
				}
			}
			out += string([]byte{b})
			i += 2
			continue
		}
		out += string(path[i])
	}
	return out
}

func TestCompileErrors(t *testing.T) {
	tests := map[string]func(r *Configurator[string]){
		"invalid requirement": func(r *Configurator[string]) { r.Add("a", "/a/{id}", "").SetRequirement("id", "(?<=x)\\d+") },
		"duplicate variable":  func(r *Configurator[string]) { r.Add("a", "/a/{id}/{id}", "") },
		"digit variable":      func(r *Configurator[string]) { r.Add("a", "/a/{1id}", "") },
		"host and path share": func(r *Configurator[string]) { r.Add("a", "/a/{id}", "").SetHost("{id}.example.com") },
	}
	for name, configure := range tests {
		collection := NewCollection()
		configure(NewConfigurator[string](collection))
		if _, err := NewRouter(collection); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestCollectionAndGroups(t *testing.T) {
	collection := NewCollection()
	r := NewConfigurator[string](collection)
	admin := r.Group("/admin/", "admin_")
	admin.Get("dashboard", "/", "a")
	admin.Group("users", "user_").Get("show", "{id}", "b")
	r.Get("dup", "/one", "c")
	r.Get("dup", "/two", "d") // replaces and moves to the end

	if collection.Len() != 3 {
		t.Fatalf("len = %d", collection.Len())
	}
	wantPaths := map[string]string{
		"admin_dashboard": "/admin",
		"admin_user_show": "/admin/users/{id}",
		"dup":             "/two",
	}
	for name, path := range wantPaths {
		route := collection.Get(name)
		if route == nil || route.Path != path {
			t.Errorf("%s = %+v, want path %s", name, route, path)
		}
	}
	if all := collection.All(); all[len(all)-1].Name != "dup" {
		t.Errorf("replaced route should be last")
	}
	collection.Remove("dup")
	collection.Remove("missing")
	if collection.Get("dup") != nil || collection.Len() != 2 {
		t.Errorf("Remove failed")
	}
}

func TestNullableDefault(t *testing.T) {
	router := newTestRouter(t, func(r *Configurator[string]) {
		r.Get("search", "/search/{term?}", "s")
	})
	m, err := router.Match(RequestContext{Method: "GET", Path: "/search"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Params["term"]; !ok || v != nil {
		t.Fatalf("term = %#v, want nil default", v)
	}
	if got, _ := router.Generate("search", nil); got != "/search" {
		t.Fatalf("got %q", got)
	}
	if got, _ := router.Generate("search", Params{"term": "go"}); got != "/search/go" {
		t.Fatalf("got %q", got)
	}
}

func TestLoadReplacesRoutesAndKeepsThemOnError(t *testing.T) {
	router, err := NewRouter(NewCollection())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := router.Match(RequestContext{Method: "GET", Path: "/"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty router: %v", err)
	}

	good := NewCollection()
	NewConfigurator[string](good).Get("home", "/", "home")
	if err := router.Load(good); err != nil {
		t.Fatal(err)
	}

	bad := NewCollection()
	c := NewConfigurator[string](bad)
	c.Get("a", "/a/{id}/{id}", "")
	c.Get("b", "/b/{x<(>}", "")
	err = router.Load(bad)
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := err.Error(); !strings.Contains(got, `route "a"`) || !strings.Contains(got, `route "b"`) {
		t.Fatalf("every invalid route must be reported: %v", got)
	}
	if m, err := router.Match(RequestContext{Method: "GET", Path: "/"}); err != nil || m.Route.Name != "home" {
		t.Fatalf("the previous routes must be kept: %v %v", m, err)
	}
}
