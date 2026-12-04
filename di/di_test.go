package di

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type db struct{ dsn string }

type repo struct{ db *db }

type mailer interface{ Send(to string) string }

type smtp struct{ from string }

func (s *smtp) Send(to string) string { return s.from + "->" + to }

type nullMailer struct{}

func (nullMailer) Send(string) string { return "" }

type newsletter struct {
	repo   *repo
	mailer mailer
	sender string
}

func newDB() *db          { return &db{dsn: "sqlite://"} }
func newRepo(d *db) *repo { return &repo{db: d} }
func newSMTP() *smtp      { return &smtp{from: "smtp"} }
func newNull() nullMailer { return nullMailer{} }
func newNewsletter(r *repo, m mailer, sender string) *newsletter {
	return &newsletter{repo: r, mailer: m, sender: sender}
}

func mustBuild(t *testing.T, b *Builder) *Container {
	t.Helper()
	c, err := b.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return c
}

func TestAutowiringByTypeInterfaceAndParameter(t *testing.T) {
	b := NewBuilder()
	b.SetParameter("app.sender", "noreply@example.com")
	// Registration order must not matter.
	b.Register(newNewsletter, Arg(2, Param("app.sender")))
	b.Register(newSMTP)
	b.Register(newRepo)
	b.Register(newDB)
	c := mustBuild(t, b)

	n, err := Get[*newsletter](c)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if n.sender != "noreply@example.com" || n.repo.db.dsn != "sqlite://" {
		t.Fatalf("unexpected service %+v", n)
	}
	if got := n.mailer.Send("bob"); got != "smtp->bob" {
		t.Fatalf("mailer autowired from its single implementation, got %q", got)
	}

	// Services are shared.
	r1, _ := Get[*repo](c)
	if r1 != n.repo {
		t.Fatal("expected the same *repo instance")
	}
	// An interface resolves to its single implementation through Get too.
	m, err := Get[mailer](c)
	if err != nil || m.Send("x") != "smtp->x" {
		t.Fatalf("Get[mailer] = %v, %v", m, err)
	}
}

func TestBuildReportsEveryWiringErrorAtOnce(t *testing.T) {
	b := NewBuilder()
	b.Register(newRepo)                                // *db missing
	b.Register(newNewsletter)                          // mailer missing, string not autowirable
	b.Register(newSMTP, Arg(3, "out of range"))        // bad index
	b.Register(newDB, Named("db.other"), As[mailer]()) // alias to a non-implementing type
	_, err := b.Build()
	var be *BuildError
	if !errors.As(err, &be) {
		t.Fatalf("expected *BuildError, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{
		`argument #2 of di.newNewsletter() has type "string"`,
		"scalar arguments cannot be autowired",
		"di.Arg(3, ...) is out of range",
		"is not assignable to it",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error should mention %q:\n%s", want, msg)
		}
	}
	if len(be.Errors) != 3 {
		t.Errorf("expected 3 errors, got %d:\n%s", len(be.Errors), msg)
	}
}

func TestMissingServiceMessage(t *testing.T) {
	b := NewBuilder()
	b.Register(newRepo)
	_, err := b.Build()
	if err == nil || !strings.Contains(err.Error(), `cannot autowire service "*github.com/MakFly/symfony-go/di.repo": argument #0 of di.newRepo() has type "*github.com/MakFly/symfony-go/di.db" but no such service exists`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAmbiguousInterfaceNeedsAlias(t *testing.T) {
	build := func(opts ...Option) (*Container, error) {
		b := NewBuilder()
		b.Register(newSMTP, opts...)
		b.Register(newNull)
		b.Register(func(m mailer) *newsletter { return &newsletter{mailer: m} })
		return b.Build()
	}
	if _, err := build(); err == nil || !strings.Contains(err.Error(), "several services match") {
		t.Fatalf("expected ambiguity error, got %v", err)
	}
	c, err := build(As[mailer]())
	if err != nil {
		t.Fatalf("Build with alias: %v", err)
	}
	if n := MustGet[*newsletter](c); n.mailer.Send("a") != "smtp->a" {
		t.Fatal("alias not honoured")
	}

	// Alias declared separately.
	b := NewBuilder()
	b.Register(newSMTP)
	b.Register(newNull)
	Alias[mailer, nullMailer](b)
	c = mustBuild(t, b)
	if m := MustGet[mailer](c); m.Send("a") != "" {
		t.Fatal("Alias not honoured")
	}
}

func TestCircularReference(t *testing.T) {
	type a struct{}
	type bb struct{}
	type cc struct{}
	b := NewBuilder()
	b.Register(func(*cc) *a { return &a{} })
	b.Register(func(*a) *bb { return &bb{} })
	b.Register(func(*bb) *cc { return &cc{} })
	_, err := b.Build()
	if err == nil || !strings.Contains(err.Error(), "circular reference detected") {
		t.Fatalf("expected a circular reference error, got %v", err)
	}
	if strings.Count(err.Error(), "->") != 3 {
		t.Fatalf("cycle path should list the 3 hops: %v", err)
	}
}

func TestCollectionInjectionPriorityAndTags(t *testing.T) {
	type registry struct{ mailers []mailer }
	b := NewBuilder()
	b.Register(newSMTP, WithTag("app.mailer"))
	b.Register(newNull, Priority(10), WithTag("app.mailer", map[string]any{"channel": "test"}))
	b.Register(func(all []mailer) *registry { return &registry{mailers: all} })
	c := mustBuild(t, b)

	r := MustGet[*registry](c)
	if len(r.mailers) != 2 {
		t.Fatalf("got %d mailers", len(r.mailers))
	}
	if _, ok := r.mailers[0].(nullMailer); !ok {
		t.Fatalf("priority 10 must come first, got %T", r.mailers[0])
	}

	tagged, err := Tagged[mailer](c, "app.mailer")
	if err != nil || len(tagged) != 2 {
		t.Fatalf("Tagged = %v, %v", tagged, err)
	}
	if _, err := Tagged[*repo](c, "app.mailer"); err == nil {
		t.Fatal("Tagged with a wrong type must fail")
	}
	all, err := All[mailer](c)
	if err != nil || len(all) != 2 {
		t.Fatalf("All = %v, %v", all, err)
	}
}

type subscriber interface{ Subscribe() }

type sub struct{ container *Container }

func (s *sub) Subscribe() {}

func TestAutoconfigureTagsAndInit(t *testing.T) {
	b := NewBuilder()
	Autoconfigure[subscriber](b, "kernel.event_subscriber")
	AutoconfigureInit(b, func(c *Container, s *sub) error {
		s.container = c
		return nil
	})
	b.Register(func() *sub { return &sub{} })
	b.Register(newDB)
	// Services added by a compiler pass are autoconfigured too.
	b.AddCompilerPass(func(b *Builder) error {
		b.Register(func() subscriber { return &sub{} }, Named("late"))
		return nil
	})
	c := mustBuild(t, b)

	subs, err := Tagged[subscriber](c, "kernel.event_subscriber")
	if err != nil || len(subs) != 2 {
		t.Fatalf("Tagged = %v, %v", subs, err)
	}
	s := MustGet[*sub](c)
	if s.container != c {
		t.Fatal("init not applied")
	}
	for _, info := range c.Definitions() {
		if info.Type == TypeID(nil) {
			t.Fatal("unexpected nil type")
		}
		if strings.HasSuffix(info.ID, ".db") && len(info.Tags) != 0 {
			t.Fatalf("db must not be tagged: %+v", info)
		}
	}
}

func TestConstructorErrorAndPanicAreReportedEveryTime(t *testing.T) {
	boom := errors.New("connection refused")
	b := NewBuilder()
	b.Register(func() (*db, error) { return nil, boom })
	b.Register(newRepo)
	b.Register(func() *smtp { panic("kaboom") })
	c := mustBuild(t, b)

	for range 2 {
		_, err := Get[*repo](c)
		if !errors.Is(err, boom) {
			t.Fatalf("expected the constructor error to be wrapped, got %v", err)
		}
		if !strings.Contains(err.Error(), "cannot build argument #0") {
			t.Fatalf("error should name the failing argument: %v", err)
		}
		if _, err := Get[*smtp](c); err == nil || !strings.Contains(err.Error(), "panicked: kaboom") {
			t.Fatalf("expected the panic as an error, got %v", err)
		}
	}
}

func TestOverrideNamedAndReplace(t *testing.T) {
	b := NewBuilder()
	b.Register(newSMTP)
	b.Register(func() *smtp { return &smtp{from: "override"} }) // later definition wins
	b.Register(func() *smtp { return &smtp{from: "bulk"} }, Named("mailer.bulk"))
	b.Register(func(m *smtp, bulk *smtp) [2]string { return [2]string{m.from, bulk.from} }, Arg(1, Ref("mailer.bulk")))
	c := mustBuild(t, b)

	if got := MustGet[[2]string](c); got != [2]string{"override", "bulk"} {
		t.Fatalf("got %v", got)
	}
	if bulk, err := GetNamed[*smtp](c, "mailer.bulk"); err != nil || bulk.from != "bulk" {
		t.Fatalf("GetNamed = %v, %v", bulk, err)
	}
	if _, err := GetNamed[*repo](c, "mailer.bulk"); err == nil {
		t.Fatal("GetNamed with a wrong type must fail")
	}
	var nf *NotFoundError
	if _, err := Get[*repo](c); !errors.As(err, &nf) {
		t.Fatalf("expected NotFoundError, got %v", err)
	}

	// Replace works only before the first use.
	b2 := NewBuilder()
	b2.Register(newSMTP)
	b2.Register(func(m mailer) *newsletter { return &newsletter{mailer: m} })
	c2 := mustBuild(t, b2)
	// The double replaces whatever would be injected for the mailer interface.
	if err := Replace[mailer](c2, nullMailer{}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := MustGet[*newsletter](c2).mailer.Send("x"); got != "" {
		t.Fatalf("replacement not injected, got %q", got)
	}
	if err := Replace[mailer](c2, nullMailer{}); err == nil {
		t.Fatal("Replace after initialization must fail")
	}
}

func TestArgLiteralsConversionsAndVariadic(t *testing.T) {
	type cfg struct {
		timeout time.Duration
		hosts   []string
		c       *Container
	}
	ctor := func(c *Container, timeout time.Duration, hosts ...string) *cfg {
		return &cfg{timeout: timeout, hosts: hosts, c: c}
	}

	b := NewBuilder()
	b.SetParameter("timeout", 5*time.Second)
	b.Register(ctor, Arg(1, Param("timeout")), Arg(2, []string{"a", "b"}))
	c := mustBuild(t, b)
	got := MustGet[*cfg](c)
	if got.timeout != 5*time.Second || len(got.hosts) != 2 || got.c != c {
		t.Fatalf("got %+v", got)
	}

	// Variadic left empty when not bound.
	b = NewBuilder()
	b.Register(ctor, Arg(1, time.Second))
	if got := MustGet[*cfg](mustBuild(t, b)); got.hosts != nil {
		t.Fatalf("variadic should be empty, got %v", got.hosts)
	}

	// A string is never silently converted to a number.
	b = NewBuilder()
	b.Register(ctor, Arg(1, "5s"))
	if _, err := b.Build(); err == nil || !strings.Contains(err.Error(), "not assignable") {
		t.Fatalf("expected a type error, got %v", err)
	}
	// Missing parameter.
	b = NewBuilder()
	b.Register(ctor, Arg(1, Param("nope")))
	if _, err := b.Build(); err == nil || !strings.Contains(err.Error(), `parameter "nope"`) {
		t.Fatalf("expected a missing parameter error, got %v", err)
	}
}

func TestParametersAccess(t *testing.T) {
	b := NewBuilder()
	b.SetParameter("kernel.debug", true)
	c := mustBuild(t, b)
	if v, err := GetParameter[bool](c, "kernel.debug"); err != nil || !v {
		t.Fatalf("GetParameter = %v, %v", v, err)
	}
	if _, err := GetParameter[string](c, "kernel.debug"); err == nil {
		t.Fatal("wrong type must fail")
	}
	if _, err := GetParameter[string](c, "missing"); err == nil {
		t.Fatal("missing parameter must fail")
	}
	if _, ok := c.Parameter("kernel.debug"); !ok || len(c.Parameters()) != 1 {
		t.Fatal("Parameter/Parameters mismatch")
	}
}

func TestConcurrentGetBuildsOnce(t *testing.T) {
	var built atomic.Int32
	b := NewBuilder()
	b.Register(func() *db {
		built.Add(1)
		time.Sleep(time.Millisecond)
		return &db{}
	})
	b.Register(newRepo)
	c := mustBuild(t, b)

	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Get[*repo](c); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if built.Load() != 1 {
		t.Fatalf("constructor ran %d times", built.Load())
	}
}

func TestRegisterRejectsNonConstructors(t *testing.T) {
	for _, bad := range []any{nil, 42, func() {}, func() error { return nil }, func() (int, int) { return 0, 0 }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Register(%T) should panic", bad)
				}
			}()
			NewBuilder().Register(bad)
		}()
	}
	b := NewBuilder()
	if _, err := b.Build(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Build(); err == nil {
		t.Fatal("second Build must fail")
	}
}
