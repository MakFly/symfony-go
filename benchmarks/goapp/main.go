// Command benchapp is the Symfony Go side of the benchmark: the same routes,
// templates, validation rules and database query as the Symfony application
// in ../symfony.
package main

import (
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/templatingbundle"
	"github.com/MakFly/symfony-go/validator"
	"github.com/MakFly/symfony-go/validatorbundle"
	_ "modernc.org/sqlite"
)

// "all:" matters: without it, go:embed skips the files whose name starts
// with an underscore, such as the _post partial.
//
//go:embed all:templates
var templateFiles embed.FS

// Post is the entity read by /posts.
type Post struct {
	ID        int64
	Title     string
	Slug      string
	Body      string
	Published bool
	CreatedAt time.Time
}

// PostInput is the payload validated by POST /api/validate.
type PostInput struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Constraints mirrors the #[Assert] attributes of the Symfony DTO.
func (in *PostInput) Constraints(m *validator.Metadata) {
	m.Property(&in.Title, validator.NotBlank{}, validator.Length{Max: 120})
	m.Property(&in.Body, validator.NotBlank{})
}

type BenchController struct {
	framework.AbstractController
	posts *database.Repository[Post]
}

func NewBenchController(db *database.DB) (*BenchController, error) {
	posts, err := database.NewRepository[Post](db, "posts")
	if err != nil {
		return nil, err
	}
	return &BenchController{posts: posts}, nil
}

func (c *BenchController) Routes(r *framework.Routes) {
	r.Get("plaintext", "/plaintext", c.Plaintext)
	r.Get("json", "/json", c.JSONAction)
	r.Get("hello", "/hello/{name}", c.Hello)
	r.Get("posts", "/posts", c.Posts)
	r.Get("post", "/posts/{slug}", c.Post)
	r.Post("validate", "/api/validate", c.Validate)
}

func (c *BenchController) Plaintext(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return httpfoundation.NewResponse("Hello, World!").SetHeader("Content-Type", "text/plain; charset=UTF-8"), nil
}

func (c *BenchController) JSONAction(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.JSON(map[string]string{"message": "Hello, World!"})
}

func (c *BenchController) Hello(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.Render(r, "hello.html.tmpl", framework.TemplateVars{"name": r.Attributes.String("name")})
}

func (c *BenchController) Posts(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	posts, err := c.posts.FindBy(r.Context(), database.Criteria{"published": true},
		database.OrderBy("created_at", database.Desc), database.OrderBy("id", database.Desc), database.Limit(20))
	if err != nil {
		return nil, err
	}
	return c.Render(r, "posts/index.html.tmpl", framework.TemplateVars{"posts": posts})
}

func (c *BenchController) Post(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	post, err := c.posts.FindOneBy(r.Context(), database.Criteria{"slug": r.Attributes.String("slug"), "published": true})
	if errors.Is(err, database.ErrNotFound) {
		return nil, c.CreateNotFoundException("Post not found", err)
	}
	if err != nil {
		return nil, err
	}
	return c.Render(r, "posts/show.html.tmpl", framework.TemplateVars{"post": post})
}

func (c *BenchController) Validate(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input PostInput
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(map[string]any{"valid": true, "title": input.Title})
}

func newKernel(env string, debug bool) *framework.Kernel {
	return framework.NewKernel(env, debug, framework.Options{
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					// Symfony without Monolog writes no line per request:
					// neither does this side. Errors are still logged.
					cfg.Logger = slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
				}),
				templatingbundle.New(func(cfg *templatingbundle.Config) {
					sub, err := fs.Sub(templateFiles, "templates")
					if err != nil {
						panic(err)
					}
					cfg.FS = sub
				}),
				validatorbundle.New(),
				databasebundle.New(),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(NewBenchController)
		},
	})
}

func main() {
	os.Exit(framework.Run(newKernel))
}
