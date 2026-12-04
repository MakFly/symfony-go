// Package src is the root of the application code. Symfony: the App\
// namespace, whose Kernel lives in src/Kernel.php.
package src

import (
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/skeleton/app/config"
)

// NewKernel creates the kernel of the application for an environment.
func NewKernel(env string, debug bool) *framework.Kernel {
	return framework.NewKernel(env, debug, framework.Options{
		Bundles:  config.Bundles,
		Services: config.Services,
		Routes:   config.Routes,
	})
}
