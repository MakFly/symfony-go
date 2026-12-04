// Command symfony-go creates Symfony Go applications.
//
//	symfony-go new my-project
//	cd my-project
//	bin/console server:start
//
// Symfony: the `symfony new` command of the Symfony CLI.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/skeleton"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := console.NewApplication("Symfony Go installer", framework.Version)
	app.Add(newCommand())
	os.Exit(app.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func newCommand() console.Command {
	return console.NewCommand("new", "Create a new Symfony Go application", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		dir := in.Argument("directory")

		opts, err := frameworkSource(in.Option("framework"), in.Option("framework-version"), framework.Version, skeleton.SourceDir())
		if err != nil {
			return err
		}
		opts.Module = in.Option("module")
		if err := skeleton.Install(dir, opts); err != nil {
			return err
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = dir
		}
		io.Text(fmt.Sprintf("Application created in <info>%s</info>", abs))
		if opts.FrameworkPath != "" {
			io.Text(fmt.Sprintf("Using the framework from <info>%s</info>", opts.FrameworkPath))
		} else {
			io.Text(fmt.Sprintf("Using Symfony Go <info>%s</info>", opts.FrameworkVersion))
		}

		if !in.OptionBool("no-tidy") {
			tidy := exec.CommandContext(ctx, "go", "mod", "tidy")
			tidy.Dir = dir
			if output, err := tidy.CombinedOutput(); err != nil {
				// The files are in place: explain how to finish by hand
				// rather than deleting the project.
				io.Warning(
					"The application was created, but its dependencies could not be resolved:",
					string(output),
					fmt.Sprintf("Fix the problem, then run \"go mod tidy\" in %s.", abs),
				)
				return console.Exit(1)
			}
		}

		io.Success("Your project is now ready")
		io.Listing(
			fmt.Sprintf("Go to the project: <info>cd %s</info>", dir),
			"Start the server: <info>bin/console server:start</info>",
			"List the commands: <info>bin/console list</info>",
			"Run the tests: <info>go test ./...</info>",
		)
		return nil
	}).
		AddArgument("directory", console.ArgRequired, "Directory of the project to create").
		AddOption("module", "", console.ValueRequired, "Go module path of the application", "app").
		AddOption("framework-version", "", console.ValueRequired, "Version of the framework to require (default: the version of this installer)").
		AddOption("framework", "", console.ValueRequired, "Use the framework from a local directory instead (adds a replace directive)").
		AddOption("no-tidy", "", console.ValueNone, `Do not run "go mod tidy"`)
}

// frameworkSource decides where the new application gets the framework
// from, in this order: what the command line asks for; the version of this
// installer when it is a release; the checkout this installer was built
// from, when it is a development build.
func frameworkSource(pathOption, versionOption, installerVersion, sourceDir string) (skeleton.Options, error) {
	switch {
	case pathOption != "" && versionOption != "":
		return skeleton.Options{}, errors.New("--framework and --framework-version cannot be used together")
	case pathOption != "":
		return skeleton.Options{FrameworkPath: pathOption}, nil
	case versionOption != "":
		return skeleton.Options{FrameworkVersion: versionOption}, nil
	case framework.IsReleaseVersion(installerVersion):
		return skeleton.Options{FrameworkVersion: installerVersion}, nil
	case sourceDir != "":
		return skeleton.Options{FrameworkPath: sourceDir}, nil
	}
	return skeleton.Options{}, errors.New("this installer is a development build and its sources are not on this machine: " +
		"pass --framework-version=vX.Y.Z to use a published version, or --framework=<directory> to use a local checkout")
}
