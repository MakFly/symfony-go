// Package console is the Symfony Go equivalent of the Symfony Console
// component, the library behind bin/console.
//
// It keeps Symfony's vocabulary and behaviour (commands, input definition,
// output formatter tags, SymfonyStyle, CommandTester) while exposing an
// idiomatic Go API built on the standard library only.
//
// # Commands
//
// A command implements [Command]: Configure declares its name, arguments and
// options on a [Definition] (Symfony: configure()), Execute does the work
// (Symfony: execute()). Returning nil exits with status 0, returning an error
// exits with status 1, and [Exit] / [ExitWith] select another status.
//
//	type createUser struct{}
//
//	func (createUser) Configure(def *console.Definition) {
//		def.SetName("app:create-user").
//			SetDescription("Creates a new user").
//			AddArgument("email", console.ArgRequired, "The user email").
//			AddOption("admin", "a", console.ValueNone, "Grant the admin role")
//	}
//
//	func (createUser) Execute(ctx context.Context, in *console.Input, out *console.Output) error {
//		io := console.NewStyle(in, out)
//		io.Success("Created " + in.Argument("email"))
//		return nil
//	}
//
// Small commands can be declared inline with [NewCommand]. Commands may also
// implement the optional [Initializer] and [Interactor] interfaces, the
// equivalents of Symfony's initialize() and interact() hooks.
//
// # Application
//
// An [Application] is a registry of commands plus the global options every
// Symfony developer knows: --help/-h, --quiet/-q, --verbose/-v|-vv|-vvv,
// --version/-V, --ansi/--no-ansi and --no-interaction/-n. It ships the "list"
// (default) and "help" commands, resolves abbreviations ("deb:rou" for
// "debug:router"), suggests alternatives for unknown commands, and renders
// errors as Symfony-style blocks on the error output.
//
//	app := console.NewApplication("My App", "1.0.0")
//	app.Add(createUser{})
//	os.Exit(app.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
//
// Run never calls os.Exit and passes the context through untouched: wiring
// signals is the caller's job.
//
// # Output
//
// [Output] understands Symfony's formatter tags: <info>, <comment>, <error>,
// <question>, inline styles such as <fg=red;bg=blue;options=bold>, hyperlinks
// with <href=URL>, and the closing forms </info> and </>. Tags are turned
// into ANSI escape sequences when the output is decorated and stripped
// otherwise. Use [Escape] on untrusted text. [Style] is the equivalent of
// SymfonyStyle: titles, blocks, tables and interactive questions.
//
// # Testing
//
// [CommandTester] and [ApplicationTester] run commands in memory with
// deterministic, undecorated output, like their Symfony namesakes.
//
// # Concurrency
//
// An [Application] must be fully configured before Run is called; after that
// it is read-only and Run may be called from several goroutines. An [Output]
// may be shared between goroutines. An [Input] belongs to a single command
// execution and is not safe for concurrent use.
package console
