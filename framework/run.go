package framework

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/dotenv"
)

// Run is the entry point of an application: bin/console and
// public/index.php in one binary.
//
//	func main() {
//		os.Exit(framework.Run(src.NewKernel))
//	}
//
// It loads the .env files, resolves the environment (--env, APP_ENV) and the
// debug flag (--no-debug, APP_DEBUG), boots the kernel and runs the console
// command given on the command line: "server:start" serves HTTP,
// "debug:router" lists the routes, and so on. It returns the exit code.
// Symfony: the Runtime component.
func Run(newKernel func(env string, debug bool) *Kernel) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return RunWith(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, newKernel)
}

// RunWith is Run with explicit arguments and streams, for tests and
// embedding.
func RunWith(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newKernel func(env string, debug bool) *Kernel) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "\n  [ERROR] %s\n\n", strings.ReplaceAll(err.Error(), "\n", "\n          "))
		return 1
	}

	// --env must be known before the .env files are read: it decides which
	// ones are. Set as a real variable, it wins over any file.
	if env := console.ParameterOption(args, []string{"--env", "-e"}, ""); env != "" {
		if err := os.Setenv("APP_ENV", env); err != nil {
			return fail(err)
		}
		if err := dotenv.Protect("APP_ENV"); err != nil {
			return fail(err)
		}
	}
	env, err := dotenv.BootEnv(ProjectDir(), "dev")
	if err != nil {
		return fail(err)
	}
	debug := env != "prod"
	if raw, ok := os.LookupEnv("APP_DEBUG"); ok && raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return fail(fmt.Errorf("APP_DEBUG must be a boolean (0 or 1), got %q", raw))
		}
		debug = parsed
	}
	if console.HasParameterOption(args, "--no-debug") {
		debug = false
	}

	kernel := newKernel(env, debug)
	if err := kernel.Boot(); err != nil {
		return fail(err)
	}
	defer func() {
		if err := kernel.Shutdown(context.Background()); err != nil {
			fmt.Fprintf(stderr, "shutdown: %v\n", err)
		}
	}()

	app := console.NewApplication("Symfony Go", fmt.Sprintf("%s (env: %s, debug: %v)", Version, env, debug))
	app.Definition().
		AddOption("env", "e", console.ValueRequired, "The Environment name.", env).
		AddOption("no-debug", "", console.ValueNone, "Switch off debug mode.")
	commands, err := di.Tagged[console.Command](kernel.Container(), TagCommand)
	if err != nil {
		return fail(err)
	}
	app.Add(commands...)
	return app.Run(ctx, args, stdin, stdout, stderr)
}

// BootTest creates and boots the kernel of the application in the "test"
// environment, loading .env and .env.test first, and shuts it down when the
// test ends. Symfony: KernelTestCase::bootKernel().
func BootTest(t TB, newKernel func(env string, debug bool) *Kernel) *Kernel {
	t.Helper()
	previous, had := os.LookupEnv("APP_ENV")
	if err := os.Setenv("APP_ENV", "test"); err != nil {
		t.Fatalf("cannot set APP_ENV: %v", err)
	}
	t.Cleanup(func() {
		if had {
			os.Setenv("APP_ENV", previous)
		} else {
			os.Unsetenv("APP_ENV")
		}
	})
	if _, err := dotenv.BootEnv(ProjectDir(), "test"); err != nil {
		t.Fatalf("cannot load the .env files: %v", err)
	}
	kernel := newKernel("test", true)
	if err := kernel.Boot(); err != nil {
		t.Fatalf("cannot boot the kernel: %v", err)
	}
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return kernel
}

func funcName(fn any) string {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func || v.IsNil() {
		return fmt.Sprintf("%T", fn)
	}
	f := runtime.FuncForPC(v.Pointer())
	if f == nil {
		return "func"
	}
	name := strings.TrimSuffix(f.Name(), "-fm")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}
