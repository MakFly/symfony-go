package config

import (
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/skeleton/app/src/command"
	"github.com/MakFly/symfony-go/skeleton/app/src/controller"
	"github.com/MakFly/symfony-go/skeleton/app/src/eventsubscriber"
	"github.com/MakFly/symfony-go/skeleton/app/src/repository"
	"github.com/MakFly/symfony-go/skeleton/app/src/service"
)

// Services registers the services of the application.
// Symfony: config/services.yaml.
//
// Each line registers a constructor. Its arguments are autowired from their
// types, and the service is autoconfigured from the interfaces it
// implements: a controller declares routes, a console.Command becomes a
// command, an event.Subscriber listens to events. There is no directory
// scanning: a new service is one new line here.
func Services(services *di.Builder) {
	// Parameters. Symfony: the "parameters:" section.
	services.SetParameter("app.greeting", "Hello")

	// A scalar argument cannot be guessed from its type: bind it.
	services.Register(service.NewGreeter, di.Arg(0, di.Param("app.greeting")))

	// Model: the repositories.
	services.Register(repository.NewPostRepository)

	// Controllers.
	services.Register(controller.NewHomeController)
	services.Register(controller.NewBlogController)

	services.Register(command.NewGreetCommand)
	services.Register(eventsubscriber.NewSecurityHeadersSubscriber)
}
