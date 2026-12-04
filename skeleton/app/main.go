// Command app is the single entry point of the application: what
// bin/console and public/index.php are in a Symfony project.
//
//	go run . server:start     serve the application over HTTP
//	go run . debug:router     list the routes
//	go run . list             list every command
//
// bin/console is a shortcut for "go run .".
package main

import (
	"os"

	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/skeleton/app/src"
)

func main() {
	os.Exit(framework.Run(src.NewKernel))
}
