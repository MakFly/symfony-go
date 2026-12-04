// Package controller holds the controllers of the application.
// Symfony: src/Controller/.
package controller

import (
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/skeleton/app/src/service"
)

// HomeController is a controller: a service whose methods answer requests.
type HomeController struct {
	framework.AbstractController
	greeter *service.Greeter
}

// NewHomeController is registered in config/services.go; its arguments are
// autowired.
func NewHomeController(greeter *service.Greeter) *HomeController {
	return &HomeController{greeter: greeter}
}

// Routes declares the routes of the controller, next to its actions.
// Symfony: the #[Route] attributes.
func (c *HomeController) Routes(r *framework.Routes) {
	r.Get("app_home", "/", c.Index)
	// {name?World}: an optional variable with a default value.
	r.Get("app_hello", "/hello/{name?World}", c.Hello)
}

// Index renders the homepage.
func (c *HomeController) Index(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.Render(r, "home/index.html.tmpl", framework.TemplateVars{
		"greeting": c.greeter.Greet(""),
	})
}

// Hello greets the name found in the URL.
func (c *HomeController) Hello(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.Render(r, "home/index.html.tmpl", framework.TemplateVars{
		"greeting": c.greeter.Greet(r.Attributes.String("name")),
	})
}
