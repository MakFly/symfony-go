package controller

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/routing"
	"github.com/MakFly/symfony-go/skeleton/app/src/entity"
	"github.com/MakFly/symfony-go/skeleton/app/src/repository"
	"github.com/MakFly/symfony-go/validator"
)

// BlogController is the C of MVC: it asks the model (the repository) for
// data and gives it to the view (the templates).
type BlogController struct {
	framework.AbstractController
	posts *repository.PostRepository
}

// NewBlogController is registered in config/services.go.
func NewBlogController(posts *repository.PostRepository) *BlogController {
	return &BlogController{posts: posts}
}

// Routes declares the routes of the controller, under /blog.
func (c *BlogController) Routes(r *framework.Routes) {
	blog := r.Group("/blog", "blog_")
	blog.Get("index", "/", c.Index)
	blog.Get("show", "/{slug}", c.Show).SetRequirement("slug", "[a-z0-9-]+")
	r.Post("api_post_create", "/api/posts", c.Create)
}

// Index lists the published posts.
func (c *BlogController) Index(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	posts, err := c.posts.FindPublished(r.Context())
	if err != nil {
		return nil, err
	}
	return c.Render(r, "blog/index.html.tmpl", framework.TemplateVars{"posts": posts})
}

// Show displays one post, found by the slug of the URL.
func (c *BlogController) Show(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	post, err := c.posts.FindPublishedBySlug(r.Context(), r.Attributes.String("slug"))
	if errors.Is(err, database.ErrNotFound) {
		return nil, c.CreateNotFoundException("This post does not exist.", err)
	}
	if err != nil {
		return nil, err
	}
	return c.Render(r, "blog/show.html.tmpl", framework.TemplateVars{"post": post})
}

// PostInput is the payload of POST /api/posts.
type PostInput struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	Published bool   `json:"published"`
}

// Constraints declares the validation rules of the payload.
// Symfony: the #[Assert\…] attributes.
func (in *PostInput) Constraints(m *validator.Metadata) {
	m.Property(&in.Title, validator.NotBlank{}, validator.Length{Max: 120})
	m.Property(&in.Body, validator.NotBlank{})
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(title string) string {
	return strings.Trim(notSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
}

// Create stores a post. The payload is decoded and validated; an invalid
// one is answered with a 422 listing the violations.
func (c *BlogController) Create(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input PostInput
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	post := &entity.Post{
		Title:     strings.TrimSpace(input.Title),
		Slug:      slugify(input.Title),
		Body:      input.Body,
		Published: input.Published,
		CreatedAt: time.Now().UTC(),
	}
	if post.Slug == "" {
		return nil, httpkernel.UnprocessableEntity("The title must contain at least one letter or digit.")
	}

	// Checking that the slug is free and inserting must be one operation:
	// in a transaction, two requests cannot both pass the check.
	err := c.posts.DB().Transaction(r.Context(), func(ctx context.Context) error {
		taken, err := c.posts.Count(ctx, database.Criteria{"slug": post.Slug})
		if err != nil {
			return err
		}
		if taken > 0 {
			return httpkernel.Conflict("A post with this title already exists.")
		}
		return c.posts.Save(ctx, post)
	})
	if err != nil {
		return nil, err
	}

	location, err := c.GenerateURL("blog_show", routing.Params{"slug": post.Slug})
	if err != nil {
		return nil, err
	}
	resp, err := c.JSON(post, http.StatusCreated)
	if err != nil {
		return nil, err
	}
	return resp.SetHeader("Location", location), nil
}
