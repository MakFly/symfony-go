package config

import "github.com/MakFly/symfony-go/framework"

// Routes declares where the routes of the application come from.
// Symfony: config/routes.yaml.
func Routes(routes *framework.RouteConfigurator) {
	// The routes each controller declares in its Routes method.
	// Symfony: controllers: { resource: ../src/Controller/, type: attribute }
	routes.ImportControllers()
}
