// Package tests holds the functional tests of the application.
// Symfony: tests/ with WebTestCase.
package tests

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/browserkit"
	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/skeleton/app/src"
	"github.com/MakFly/symfony-go/skeleton/app/src/command"
)

// bootKernel boots the kernel in the test environment, on an empty
// in-memory database (see .env.test) brought to the latest schema.
// Symfony: KernelTestCase::bootKernel().
func bootKernel(t *testing.T) *framework.Kernel {
	t.Helper()
	// The driver is imported in config/packages/database_driver.go.
	if !slices.Contains(sql.Drivers(), "sqlite") {
		t.Skip("no SQLite driver is linked in: there is no database to test against")
	}
	kernel := framework.BootTest(t, src.NewKernel)
	migrator, err := di.Get[*database.Migrator](kernel.Container())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(context.Background()); err != nil {
		t.Fatalf("cannot migrate the test database: %v", err)
	}
	return kernel
}

// newClient returns a browser on a freshly booted application.
// Symfony: static::createClient().
func newClient(t *testing.T) *browserkit.Client {
	t.Helper()
	return browserkit.NewClient(t, bootKernel(t))
}

func TestHomepage(t *testing.T) {
	newClient(t).Get("/").
		AssertSuccessful().
		AssertSee("<h1>Hello, World!</h1>").
		AssertSee(`href="/blog"`).
		AssertHeader("X-Frame-Options", "DENY")
}

func TestHelloGreetsTheNameOfTheURL(t *testing.T) {
	client := newClient(t)
	client.Get("/hello/Fabien").AssertSuccessful().AssertSee("Hello, Fabien!")
	// The variable is optional and HTML is escaped.
	client.Get("/hello").AssertSuccessful().AssertSee("Hello, World!")
	client.Get("/hello/%3Cb%3E").AssertSuccessful().AssertDontSee("<b>!")
}

func TestBlog(t *testing.T) {
	client := newClient(t)
	client.Get("/blog").AssertSuccessful().AssertSee("No post yet")

	// Create a post through the API: the controller validates the payload,
	// the repository stores the entity.
	created := client.JSON(http.MethodPost, "/api/posts", map[string]any{
		"title": "Hello <World>", "body": "First line.\nSecond line.", "published": true,
	}).AssertStatus(http.StatusCreated).AssertHeader("Location", "/blog/hello-world")
	var post struct {
		ID   int64
		Slug string
	}
	created.DecodeJSON(&post)
	if post.ID != 1 || post.Slug != "hello-world" {
		t.Fatalf("unexpected post: %+v", post)
	}
	client.JSON(http.MethodPost, "/api/posts", map[string]any{"title": "A draft", "body": "Not yet."}).
		AssertStatus(http.StatusCreated)

	// The view lists the published post only, with its title escaped.
	client.Get("/blog").AssertSuccessful().
		AssertSee(`<a href="/blog/hello-world">Hello &lt;World&gt;</a>`).
		AssertDontSee("A draft")
	client.Get("/blog/hello-world").AssertSuccessful().
		AssertSee("<h1>Hello &lt;World&gt;</h1>").
		AssertSee("First line.<br>")
	client.Get("/blog/a-draft").AssertStatus(http.StatusNotFound)
	client.Get("/blog/unknown").AssertStatus(http.StatusNotFound)
}

func TestCreatePostRejectsBadInput(t *testing.T) {
	client := newClient(t)

	var problem struct {
		Violations []struct {
			PropertyPath string `json:"propertyPath"`
		} `json:"violations"`
	}
	client.JSON(http.MethodPost, "/api/posts", map[string]string{"title": "", "body": ""}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertHeader("Content-Type", "application/problem+json").
		DecodeJSON(&problem)
	if len(problem.Violations) != 2 || problem.Violations[0].PropertyPath != "title" || problem.Violations[1].PropertyPath != "body" {
		t.Fatalf("unexpected violations: %+v", problem)
	}
	client.JSON(http.MethodPost, "/api/posts", map[string]string{"title": "!!!", "body": "x"}).
		AssertStatus(http.StatusUnprocessableEntity)
	client.JSON(http.MethodPost, "/api/posts", map[string]any{"title": "x", "body": "y", "admin": true}).
		AssertStatus(http.StatusBadRequest)
	client.JSON(http.MethodGet, "/api/posts", nil).
		AssertStatus(http.StatusMethodNotAllowed).
		AssertHeader("Allow", "POST")

	// The same title twice is a conflict, not a second row.
	client.JSON(http.MethodPost, "/api/posts", map[string]string{"title": "Unique", "body": "x"}).AssertStatus(http.StatusCreated)
	client.JSON(http.MethodPost, "/api/posts", map[string]string{"title": "unique!", "body": "y"}).AssertStatus(http.StatusConflict)
}

func TestEachTestStartsFromAnEmptyDatabase(t *testing.T) {
	// Posts created by the other tests are not here.
	newClient(t).Get("/blog").AssertSuccessful().AssertSee("No post yet")
}

func TestUnknownPageIsA404(t *testing.T) {
	newClient(t).Get("/nope").AssertStatus(http.StatusNotFound)
}

func TestGreetCommand(t *testing.T) {
	cmd, err := di.Get[*command.GreetCommand](bootKernel(t).Container())
	if err != nil {
		t.Fatal(err)
	}
	tester := console.NewCommandTester(cmd)
	if code := tester.Execute(context.Background(), "Ada", "--shout"); code != 0 {
		t.Fatalf("exit code %d: %s", code, tester.ErrorDisplay())
	}
	if !strings.Contains(tester.Display(), "HELLO, ADA!") {
		t.Fatalf("unexpected output: %s", tester.Display())
	}
}
