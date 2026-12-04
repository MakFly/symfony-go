package validatorbundle_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/browserkit"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/validator"
	"github.com/MakFly/symfony-go/validatorbundle"
)

type signUp struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Age      int    `json:"age" form:"age"`
}

func (s *signUp) Constraints(m *validator.Metadata) {
	m.Property(&s.Email, validator.NotBlank{}, validator.Email{})
	m.Property(&s.Password, validator.Length{Min: 12})
	m.Property(&s.Age, validator.Range{Min: 18})
}

// free has no constraint: anything decodable is accepted.
type free struct {
	Note string `json:"note"`
}

type pages struct {
	framework.AbstractController
	validator *validator.Validator
}

func (c *pages) Routes(r *framework.Routes) {
	r.Post("signup", "/signup", c.signUp)
	r.Post("free", "/free", c.free)
	r.Get("check", "/check", c.check)
	r.Post("password", "/password", c.password)
	r.Post("loose", "/loose", c.loose)
}

// changePassword compares two fields of the request.
type changePassword struct {
	Password     string `json:"password"`
	Confirmation string `json:"confirmation"`
}

func (s *changePassword) Constraints(m *validator.Metadata) {
	m.Property(&s.Confirmation, validator.EqualTo{Value: s.Password})
}

// loose holds values whose type the client chooses.
type loose struct {
	Name any `json:"name"`
	Data any `json:"data"`
}

func (s *loose) Constraints(m *validator.Metadata) {
	m.Property(&s.Name, validator.Length{Min: 2})
	m.Property(&s.Data, validator.Valid{})
}

func (c *pages) password(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input changePassword
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(map[string]string{"status": "changed"})
}

func (c *pages) loose(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input loose
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(map[string]string{"status": "ok"})
}

func (c *pages) signUp(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input signUp
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(map[string]string{"email": input.Email}, http.StatusCreated)
}

func (c *pages) free(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input free
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(input)
}

// check uses the validator service directly, injected in the constructor.
func (c *pages) check(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	violations, err := c.validator.Validate(r.Context(), r.Query.Get("email"), validator.Email{})
	if err != nil {
		return nil, err
	}
	return c.JSON(map[string]int{"violations": violations.Len()})
}

func client(t *testing.T, env string) *browserkit.Client {
	t.Helper()
	kernel := framework.NewKernel(env, env != "prod", framework.Options{
		ProjectDir: t.TempDir(),
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Secret = "a-long-random-secret-for-tests"
					cfg.Logger = slog.New(slog.DiscardHandler)
				}),
				validatorbundle.New(),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(func(v *validator.Validator) *pages { return &pages{validator: v} })
		},
	})
	if err := kernel.Boot(); err != nil {
		t.Fatalf("boot: %v", err)
	}
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return browserkit.NewClient(t, kernel)
}

func TestInvalidPayloadIsA422ListingTheViolations(t *testing.T) {
	// The violations describe the client's own input: they are sent in
	// production too, but never with the submitted values.
	for _, env := range []string{"test", "prod"} {
		c := client(t, env)
		c.JSON("POST", "/signup", map[string]any{"email": "ada@example.com", "password": "correct horse battery", "age": 36}).
			AssertStatus(http.StatusCreated).AssertJSON(map[string]string{"email": "ada@example.com"})

		var problem struct {
			Type       string `json:"type"`
			Title      string `json:"title"`
			Status     int    `json:"status"`
			Detail     string `json:"detail"`
			Violations []struct {
				PropertyPath string            `json:"propertyPath"`
				Title        string            `json:"title"`
				Type         string            `json:"type"`
				Parameters   map[string]string `json:"parameters"`
			} `json:"violations"`
		}
		resp := c.JSON("POST", "/signup", map[string]any{"email": "not-an-email", "password": "hunter2", "age": 12}).
			AssertStatus(http.StatusUnprocessableEntity).
			AssertHeader("Content-Type", "application/problem+json").
			DecodeJSON(&problem)
		if problem.Type != "https://symfony.com/errors/validation" || problem.Title != "Validation Failed" || problem.Status != 422 {
			t.Fatalf("%s: unexpected problem: %+v", env, problem)
		}
		if len(problem.Violations) != 3 {
			t.Fatalf("%s: expected 3 violations, got %+v", env, problem.Violations)
		}
		paths := []string{problem.Violations[0].PropertyPath, problem.Violations[1].PropertyPath, problem.Violations[2].PropertyPath}
		if strings.Join(paths, ",") != "email,password,age" {
			t.Fatalf("%s: paths = %v", env, paths)
		}
		if !strings.HasPrefix(problem.Violations[0].Type, "urn:uuid:") || !strings.Contains(problem.Detail, "email: ") {
			t.Fatalf("%s: unexpected violation: %+v", env, problem.Violations[0])
		}
		if problem.Violations[1].Parameters["{{ limit }}"] != "12" {
			t.Fatalf("%s: parameters = %v", env, problem.Violations[1].Parameters)
		}
		if strings.Contains(resp.Body, "hunter2") {
			t.Fatalf("%s: the response echoes the submitted password: %s", env, resp.Body)
		}
	}
}

func TestFormsHTMLErrorsAndUnconstrainedPayloads(t *testing.T) {
	c := client(t, "test")
	c.PostForm("/signup", url.Values{"email": {"ada@example.com"}, "password": {"correct horse battery"}, "age": {"40"}}).
		AssertStatus(http.StatusCreated)
	// A browser gets an HTML error page with the same status.
	c.PostForm("/signup", url.Values{"email": {""}, "age": {"40"}}).
		AssertStatus(http.StatusUnprocessableEntity).AssertSee("Validation failed")
	c.JSON("POST", "/free", map[string]string{"note": ""}).AssertSuccessful()
	c.Get("/check?email=nope").AssertJSON(map[string]int{"violations": 1})
	c.Get("/check?email=a@b.co").AssertJSON(map[string]int{"violations": 0})
}

func TestViolationsError(t *testing.T) {
	list := validator.ViolationList{{Message: "Too short.", PropertyPath: "name"}, {Message: "Root problem."}}
	err := &validatorbundle.ViolationsError{Violations: list}
	if err.StatusCode() != 422 || err.Error() != "Validation failed: name: Too short.\nRoot problem." {
		t.Fatalf("unexpected error: %d %q", err.StatusCode(), err.Error())
	}
	var failed *validator.ValidationFailedError
	if !errors.As(err, &failed) || failed.Violations.Len() != 2 {
		t.Fatal("the validator error must be reachable with errors.As")
	}

	kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
		return []framework.Bundle{validatorbundle.New()}
	}})
	if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "ValidatorBundle needs FrameworkBundle") {
		t.Fatalf("err = %v", err)
	}
}

// The other field compared with, here the password, must not be echoed by
// the 422 response, while the server keeps the full message.
func TestComparedValueIsNotEchoed(t *testing.T) {
	for _, env := range []string{"test", "prod"} {
		c := client(t, env)
		c.JSON("POST", "/password", map[string]any{"password": "hunter2", "confirmation": "hunter2"}).AssertSuccessful()

		var problem struct {
			Detail     string `json:"detail"`
			Violations []struct {
				PropertyPath string            `json:"propertyPath"`
				Title        string            `json:"title"`
				Parameters   map[string]string `json:"parameters"`
			} `json:"violations"`
		}
		resp := c.JSON("POST", "/password", map[string]any{"password": "hunter2", "confirmation": "hunter3"}).
			AssertStatus(http.StatusUnprocessableEntity).DecodeJSON(&problem)
		if strings.Contains(resp.Body, "hunter") {
			t.Fatalf("%s: the response echoes a submitted value: %s", env, resp.Body)
		}
		if len(problem.Violations) != 1 || problem.Violations[0].PropertyPath != "confirmation" ||
			problem.Violations[0].Title != "This value should be equal to ***." ||
			problem.Detail != "confirmation: This value should be equal to ***." {
			t.Fatalf("%s: problem = %+v", env, problem)
		}
		if _, ok := problem.Violations[0].Parameters["{{ compared_value }}"]; ok {
			t.Fatalf("%s: parameters = %v", env, problem.Violations[0].Parameters)
		}
		if problem.Violations[0].Parameters["{{ compared_value_type }}"] != "string" {
			t.Fatalf("%s: parameters = %v", env, problem.Violations[0].Parameters)
		}
	}

	// Server side, the error and the violations keep everything.
	violations, err := validator.New().Validate(context.Background(), &changePassword{Password: "hunter2", Confirmation: "x"})
	if err != nil {
		t.Fatal(err)
	}
	verr := &validatorbundle.ViolationsError{Violations: violations}
	if want := `This value should be equal to "hunter2".`; violations[0].Message != want || !strings.Contains(verr.Error(), want) {
		t.Fatalf("Message = %q, Error = %q", violations[0].Message, verr.Error())
	}
	problem := verr.ProblemDetails()
	if encoded := fmt.Sprint(problem); strings.Contains(encoded, "hunter2") {
		t.Fatalf("ProblemDetails echoes the compared value: %s", encoded)
	}
}

// A value of the wrong type sent for a field of type any is the client's
// mistake: a 422 listing it, not a 500. So is a payload nested deeper than
// the validator follows.
func TestLooselyTypedPayloads(t *testing.T) {
	c := client(t, "prod")
	c.JSON("POST", "/loose", map[string]any{"name": "ada", "data": map[string]any{"k": []any{1}}}).AssertSuccessful()

	var problem struct {
		Violations []struct {
			PropertyPath string `json:"propertyPath"`
			Title        string `json:"title"`
		} `json:"violations"`
	}
	c.JSON("POST", "/loose", map[string]any{"name": 42, "data": "text"}).
		AssertStatus(http.StatusUnprocessableEntity).DecodeJSON(&problem)
	got := fmt.Sprint(problem.Violations)
	if want := "[{name This value should be of type string.} {data This value should be of type array.}]"; got != want {
		t.Fatalf("violations = %s, want %s", got, want)
	}

	var deep any = []any{}
	for range 300 {
		deep = []any{deep}
	}
	c.JSON("POST", "/loose", map[string]any{"name": "ada", "data": deep}).AssertStatus(http.StatusBadRequest)
}
