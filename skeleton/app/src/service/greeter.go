// Package service holds the business services of the application.
package service

import "strings"

// Greeter builds greetings. It is a plain service: the container builds it
// once and injects it wherever a *Greeter is asked for.
type Greeter struct {
	greeting string
}

// NewGreeter is registered in config/services.go.
func NewGreeter(greeting string) *Greeter {
	return &Greeter{greeting: greeting}
}

// Greet returns the greeting for a name.
func (g *Greeter) Greet(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "World"
	}
	return g.greeting + ", " + name + "!"
}
