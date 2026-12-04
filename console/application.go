package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sort"
	"strings"
)

// commandArgument is the name of the implicit first argument holding the
// command name, as in Symfony's application definition.
const commandArgument = "command"

// Application is a collection of commands sharing global options. It is the
// equivalent of Symfony\Component\Console\Application: it resolves the
// command to run, parses its input, runs it and renders errors.
//
// Configure the application (Add, Definition, SetDefaultCommand) before
// calling Run; Run itself does not modify the application and may be called
// concurrently.
type Application struct {
	name           string
	version        string
	def            *Definition
	commands       map[string]*registration
	aliases        map[string]*registration
	defaultCommand string
}

// registration is a command together with the definition it configured.
type registration struct {
	cmd     Command
	def     *Definition
	builtin bool
}

// NewApplication returns an application with the built-in "list" and "help"
// commands and Symfony's global options: --help/-h, --quiet/-q,
// --verbose/-v|-vv|-vvv, --version/-V, --ansi/--no-ansi and
// --no-interaction/-n. The default command is "list".
func NewApplication(name, version string) *Application {
	a := &Application{
		name:           name,
		version:        version,
		def:            NewDefinition(),
		commands:       make(map[string]*registration),
		aliases:        make(map[string]*registration),
		defaultCommand: "list",
	}
	a.def.
		AddOption("help", "h", ValueNone, "Display help for the given command. When no command is given display help for the <info>list</info> command").
		AddOption("quiet", "q", ValueNone, "Do not output any message").
		AddOption("verbose", "v|vv|vvv", ValueNone, "Increase the verbosity of messages: 1 for normal output, 2 for more verbose output and 3 for debug").
		AddOption("version", "V", ValueNone, "Display this application version").
		AddOption("ansi", "", ValueNegatable, "Force (or disable --no-ansi) ANSI output").
		AddOption("no-interaction", "n", ValueNone, "Do not ask any interactive question")
	a.add(&helpCommand{app: a}, true)
	a.add(&listCommand{app: a}, true)
	return a
}

// Name returns the application name.
func (a *Application) Name() string { return a.name }

// Version returns the application version.
func (a *Application) Version() string { return a.version }

// LongVersion returns the line printed by --version, e.g.
// "My App <info>1.0.0</info>" (Symfony: Application::getLongVersion()).
func (a *Application) LongVersion() string {
	switch {
	case a.name == "":
		return "Console Tool"
	case a.version == "":
		return a.name
	}
	return a.name + " <info>" + a.version + "</info>"
}

// Definition returns the definition holding the global options, so that a
// framework can add its own (--env/-e, --no-debug, ...). Options added here
// are accepted by every command and readable from its [Input]. The implicit
// "command" argument is not part of it.
func (a *Application) Definition() *Definition { return a.def }

// SetDefaultCommand sets the command run when no command name is given. It
// defaults to "list".
func (a *Application) SetDefaultCommand(name string) { a.defaultCommand = name }

// Add registers commands. Configure is called once on each of them.
//
// It panics when a command is nil, has no name, or when its name or one of
// its aliases is already taken, or when one of its options collides with a
// global option. The built-in "list" and "help" commands are the exception:
// adding a command with one of those names replaces the built-in.
func (a *Application) Add(cmds ...Command) {
	for _, cmd := range cmds {
		a.add(cmd, false)
	}
}

func (a *Application) add(cmd Command, builtin bool) *registration {
	if cmd == nil {
		panic("console: cannot add a nil command.")
	}
	def := NewDefinition()
	cmd.Configure(def)
	if def.name == "" {
		panic(fmt.Sprintf("console: The command defined in %T cannot have an empty name.", cmd))
	}
	if _, err := a.mergedDefinition(def, &Argument{name: commandArgument, mode: ArgRequired}); err != nil {
		panic("console: " + err.Error())
	}
	names := append([]string{def.name}, def.aliases...)
	for _, name := range names {
		existing := a.lookup(name)
		if existing == nil {
			continue
		}
		if !existing.builtin {
			panic(fmt.Sprintf("console: A command named %q already exists (%T).", name, existing.cmd))
		}
		a.remove(existing)
	}
	reg := &registration{cmd: cmd, def: def, builtin: builtin}
	a.commands[def.name] = reg
	for _, alias := range def.aliases {
		if alias != def.name {
			a.aliases[alias] = reg
		}
	}
	return reg
}

func (a *Application) remove(reg *registration) {
	delete(a.commands, reg.def.name)
	for _, alias := range reg.def.aliases {
		if a.aliases[alias] == reg {
			delete(a.aliases, alias)
		}
	}
}

// lookup returns the command registered under an exact name or alias.
func (a *Application) lookup(name string) *registration {
	if reg := a.commands[name]; reg != nil {
		return reg
	}
	return a.aliases[name]
}

// Has reports whether a command is registered under that exact name or
// alias.
func (a *Application) Has(name string) bool { return a.lookup(name) != nil }

// Commands returns a copy of the definition of every registered command,
// hidden ones included, sorted by name.
func (a *Application) Commands() []*Definition {
	regs := a.sorted(true)
	defs := make([]*Definition, len(regs))
	for i, reg := range regs {
		defs[i] = NewDefinition()
		defs[i].copyFrom(reg.def)
	}
	return defs
}

// sorted returns the registered commands sorted by name.
func (a *Application) sorted(includeHidden bool) []*registration {
	regs := make([]*registration, 0, len(a.commands))
	for _, reg := range a.commands {
		if includeHidden || !reg.def.hidden {
			regs = append(regs, reg)
		}
	}
	sort.Slice(regs, func(i, j int) bool { return regs[i].def.name < regs[j].def.name })
	return regs
}

// Find resolves a command by exact name, alias or unambiguous abbreviation:
// "deb:rou" and "d:r" both find "debug:router" (Symfony:
// Application::find()). The returned definition is a copy.
//
// The error is a *[CommandNotFoundError] carrying Symfony's messages, such as
//
//	Command "foo" is not defined.
//	Command "d:c" is ambiguous.
//	There are no commands defined in the "foo" namespace.
//
// followed by "Did you mean" suggestions when there are close matches.
func (a *Application) Find(name string) (Command, *Definition, error) {
	reg, err := a.find(name)
	if err != nil {
		return nil, nil, err
	}
	def := NewDefinition()
	def.copyFrom(reg.def)
	return reg.cmd, def, nil
}

func (a *Application) find(name string) (*registration, error) {
	if reg := a.lookup(name); reg != nil {
		return reg, nil
	}

	all := a.allNames()
	parts := strings.Split(name, ":")
	var candidates []string
	for _, fold := range []bool{false, true} {
		for _, candidate := range all {
			if prefix, _ := matchAbbreviation(parts, candidate, fold); prefix {
				candidates = append(candidates, candidate)
			}
		}
		if len(candidates) > 0 {
			break
		}
	}
	matched := false
	for _, candidate := range candidates {
		if _, full := matchAbbreviation(parts, candidate, true); full {
			matched = true
			break
		}
	}

	// No command matched, or only namespaces did.
	if !matched {
		if i := strings.LastIndex(name, ":"); i >= 0 {
			// Check that the namespace exists and contains commands.
			if _, err := a.findNamespace(name[:i]); err != nil {
				return nil, err
			}
		}
		var alternatives []string
		for _, alternative := range findAlternatives(name, all) {
			if !a.lookup(alternative).def.hidden {
				alternatives = append(alternatives, alternative)
			}
		}
		return nil, &CommandNotFoundError{
			Message:      fmt.Sprintf("Command \"%s\" is not defined.", name) + didYouMean(alternatives),
			Alternatives: alternatives,
		}
	}

	// Drop aliases of commands that are already candidates, and keep a
	// single name per command.
	if len(candidates) > 1 {
		isCandidate := make(map[string]bool, len(candidates))
		for _, candidate := range candidates {
			isCandidate[candidate] = true
		}
		seen := make(map[*registration]bool)
		var kept []string
		for _, candidate := range candidates {
			reg := a.lookup(candidate)
			if candidate != reg.def.name && (isCandidate[reg.def.name] || seen[reg]) {
				continue
			}
			seen[reg] = true
			kept = append(kept, candidate)
		}
		candidates = kept
	}

	if len(candidates) > 1 {
		var visible []string
		width := 0
		for _, candidate := range candidates {
			if !a.lookup(candidate).def.hidden {
				visible = append(visible, candidate)
				width = max(width, Width(candidate))
			}
		}
		if len(visible) > 1 {
			lines := make([]string, len(visible))
			for i, candidate := range visible {
				lines[i] = strings.TrimRight(padRight(candidate, width)+" "+a.lookup(candidate).def.description, " ")
			}
			return nil, &CommandNotFoundError{
				Message:      fmt.Sprintf("Command \"%s\" is ambiguous.\nDid you mean one of these?\n    %s.", name, strings.Join(lines, "\n    ")),
				Alternatives: visible,
			}
		}
		candidates = visible
	}

	if len(candidates) == 0 {
		return nil, &CommandNotFoundError{Message: fmt.Sprintf("The command \"%s\" does not exist.", name)}
	}
	reg := a.lookup(candidates[0])
	if reg.def.hidden {
		// A hidden command only answers to its exact name.
		return nil, &CommandNotFoundError{Message: fmt.Sprintf("The command \"%s\" does not exist.", name)}
	}
	return reg, nil
}

// allNames returns every command name and alias, sorted.
func (a *Application) allNames() []string {
	names := make([]string, 0, len(a.commands)+len(a.aliases))
	for name := range a.commands {
		names = append(names, name)
	}
	for alias := range a.aliases {
		names = append(names, alias)
	}
	sort.Strings(names)
	return names
}

// namespaces returns every namespace (and parent namespace) that contains a
// visible command, sorted.
func (a *Application) namespaces() []string {
	seen := make(map[string]bool)
	for _, reg := range a.commands {
		if reg.def.hidden {
			continue
		}
		for _, name := range append([]string{reg.def.name}, reg.def.aliases...) {
			parts := strings.Split(name, ":")
			for i := 1; i < len(parts); i++ {
				seen[strings.Join(parts[:i], ":")] = true
			}
		}
	}
	namespaces := make([]string, 0, len(seen))
	for namespace := range seen {
		namespaces = append(namespaces, namespace)
	}
	sort.Strings(namespaces)
	return namespaces
}

// findNamespace resolves a namespace by exact name or unambiguous
// abbreviation (Symfony: Application::findNamespace()).
func (a *Application) findNamespace(namespace string) (string, error) {
	all := a.namespaces()
	parts := strings.Split(namespace, ":")
	var matches []string
	exact := false
	for _, candidate := range all {
		if prefix, _ := matchAbbreviation(parts, candidate, false); prefix {
			matches = append(matches, candidate)
			exact = exact || candidate == namespace
		}
	}
	switch {
	case len(matches) == 0:
		alternatives := findAlternatives(namespace, all)
		return "", &CommandNotFoundError{
			Message:      fmt.Sprintf("There are no commands defined in the \"%s\" namespace.", namespace) + didYouMean(alternatives),
			Alternatives: alternatives,
		}
	case exact:
		return namespace, nil
	case len(matches) > 1:
		return "", &CommandNotFoundError{
			Message:      fmt.Sprintf("The namespace \"%s\" is ambiguous.\nDid you mean one of these?\n    %s.", namespace, strings.Join(matches, "\n    ")),
			Alternatives: matches,
		}
	}
	return matches[0], nil
}

func didYouMean(alternatives []string) string {
	switch len(alternatives) {
	case 0:
		return ""
	case 1:
		return "\n\nDid you mean this?\n    " + alternatives[0]
	}
	return "\n\nDid you mean one of these?\n    " + strings.Join(alternatives, "\n    ")
}

// matchAbbreviation reports whether each colon-separated part is a prefix of
// the corresponding segment of candidate. full is true when candidate has no
// extra segment. It replaces Symfony's "foo[^:]*:bar[^:]*" expression.
func matchAbbreviation(parts []string, candidate string, fold bool) (prefix, full bool) {
	segments := strings.Split(candidate, ":")
	if len(segments) < len(parts) {
		return false, false
	}
	for i, part := range parts {
		segment := segments[i]
		if fold {
			part, segment = strings.ToLower(part), strings.ToLower(segment)
		}
		if !strings.HasPrefix(segment, part) {
			return false, false
		}
	}
	return true, len(segments) == len(parts)
}

// findAlternatives returns the items of collection that are close to name,
// by Levenshtein distance or substring, segment by segment (Symfony:
// Application::findAlternatives()).
func findAlternatives(name string, collection []string) []string {
	const threshold = 1000
	scores := make(map[string]int)
	for i, subname := range strings.Split(name, ":") {
		for _, item := range collection {
			parts := strings.Split(item, ":")
			_, exists := scores[item]
			if i >= len(parts) {
				if exists {
					scores[item] += threshold
				}
				continue
			}
			distance := levenshtein(subname, parts[i])
			switch {
			case distance*3 <= len(subname) || (subname != "" && strings.Contains(parts[i], subname)):
				scores[item] += distance
			case exists:
				scores[item] += threshold
			}
		}
	}
	for _, item := range collection {
		distance := levenshtein(name, item)
		if distance*3 <= len(name) || strings.Contains(item, name) {
			if _, exists := scores[item]; exists {
				scores[item] -= distance
			} else {
				scores[item] = distance
			}
		}
	}
	var alternatives []string
	for item, score := range scores {
		if score < 2*threshold {
			alternatives = append(alternatives, item)
		}
	}
	sort.Slice(alternatives, func(i, j int) bool {
		li, lj := strings.ToLower(alternatives[i]), strings.ToLower(alternatives[j])
		if li != lj {
			return li < lj
		}
		return alternatives[i] < alternatives[j]
	})
	return alternatives
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	previous := make([]int, len(rb)+1)
	current := make([]int, len(rb)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		current[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return previous[len(rb)]
}

func padRight(s string, width int) string {
	if pad := width - Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// runOptions lets the testers make a run deterministic.
type runOptions struct {
	getenv      func(string) string
	interactive *bool // nil: detect from stdin
	decorated   *bool // nil: detect from the environment and the streams
	width       int   // 0: detect
}

// runIO is the input/output state of one run.
type runIO struct {
	out         *Output
	stdin       io.Reader
	interactive bool
}

// Run runs the command selected by args and returns its exit status. args
// must not contain the program name: pass os.Args[1:].
//
// The status is 0 on success and 1 when the input is invalid, the command is
// unknown, the command returns an error or panics, unless the command chose
// another status with [Exit] or [ExitWith]. Errors are rendered on stderr.
// Run never calls os.Exit and does not install signal handlers: ctx is passed
// to the command untouched.
//
// Each of stdout and stderr is decorated when it is a terminal (an *os.File
// in character-device mode). NO_COLOR disables decoration, FORCE_COLOR
// forces it when NO_COLOR is unset, and --ansi / --no-ansi override both.
// Questions are only asked when stdin is a terminal and neither -n nor -q is
// given.
func (a *Application) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	code, _ := a.run(ctx, args, stdin, stdout, stderr, runOptions{getenv: os.Getenv})
	return code
}

func (a *Application) run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, opts runOptions) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// The command is resolved first: its own short flags are needed to read
	// the global ones out of a combined token such as "-fn".
	name := a.commandName(args)
	named := name != ""
	if !named {
		name = a.defaultCommand
	}
	reg, err := a.find(name)
	var cmdDef *Definition
	if err == nil {
		cmdDef = reg.def
	}
	rio := a.setupIO(cmdDef, args, stdin, stdout, stderr, opts)

	if a.countFlag(cmdDef, args, "version") > 0 {
		rio.out.Writeln(a.LongVersion())
		return ExitSuccess, nil
	}
	if err != nil {
		return a.finish(rio.out, err, "")
	}

	if a.countFlag(cmdDef, args, "help") > 0 {
		// "--help" alone describes the default command, as in Symfony.
		return a.finish(rio.out, a.describeCommand(rio.out, reg.def), "")
	}

	commandArg := &Argument{name: commandArgument, mode: ArgRequired, description: "The command to execute"}
	if !named {
		commandArg.mode, commandArg.def, commandArg.rawDefault = ArgOptional, name, name
	}
	return a.runCommand(ctx, reg, args, rio, commandArg)
}

// setupIO builds the output and decides verbosity, decoration and
// interactivity from the raw arguments and the environment (Symfony:
// Application::configureIO()). cmd is the definition of the command about to
// run, or nil when it is unknown.
func (a *Application) setupIO(cmd *Definition, args []string, stdin io.Reader, stdout, stderr io.Writer, opts runOptions) *runIO {
	if opts.getenv == nil {
		opts.getenv = func(string) string { return "" }
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	out := NewOutput(stdout, stderr, false)
	switch {
	case a.countFlag(cmd, args, "ansi") > 0:
		out.SetDecorated(true)
	case a.hasRawToken(args, "--no-ansi"):
		out.SetDecorated(false)
	case opts.decorated != nil:
		out.SetDecorated(*opts.decorated)
	default:
		// Each stream is detected on its own: "cmd > file" keeps coloured
		// errors on the terminal and a clean file.
		out.setDecoration(detectDecoration(stdout, opts.getenv), detectDecoration(stderr, opts.getenv))
	}

	if opts.width > 0 {
		out.SetWidth(opts.width)
	} else {
		out.SetWidth(detectWidth(stdout, opts.getenv))
	}

	verbosity := VerbosityNormal
	switch opts.getenv("SHELL_VERBOSITY") {
	case "-1":
		verbosity = VerbosityQuiet
	case "1":
		verbosity = VerbosityVerbose
	case "2":
		verbosity = VerbosityVeryVerbose
	case "3":
		verbosity = VerbosityDebug
	}
	if a.countFlag(cmd, args, "quiet") > 0 {
		verbosity = VerbosityQuiet
	} else if n := a.countFlag(cmd, args, "verbose"); n > 0 {
		verbosity = min(Verbosity(n), VerbosityDebug)
	}
	out.SetVerbosity(verbosity)

	var interactive bool
	if opts.interactive != nil {
		interactive = *opts.interactive
	} else {
		interactive, _ = terminalInfo(stdin)
	}
	if stdin == nil || verbosity == VerbosityQuiet || a.countFlag(cmd, args, "no-interaction") > 0 {
		interactive = false
	}
	return &runIO{out: out, stdin: stdin, interactive: interactive}
}

// countFlag counts how many times a global flag appears in the raw
// arguments, before "--". Unlike Symfony's hasParameterOption() it
// understands combined short flags ("-vn", "-vvv"), because the global
// options are known before the command is. The short flags of cmd, when the
// command is known, are stepped over so that "-fn" reads like "-nf".
func (a *Application) countFlag(cmd *Definition, args []string, name string) int {
	target := a.def.optIndex[name]
	if target == nil {
		return 0
	}
	count := 0
	for _, token := range args {
		if token == "--" {
			break
		}
		if strings.HasPrefix(token, "--") {
			if token[2:] == name {
				count++
			}
			continue
		}
		if len(token) < 2 || token[0] != '-' {
			continue
		}
		for _, r := range token[1:] {
			opt := a.def.shortcuts[string(r)]
			if opt == nil && cmd != nil {
				opt = cmd.shortcuts[string(r)]
			}
			if opt == nil || opt.AcceptsValue() {
				// An unknown option, or an option whose value is the rest of
				// the token: nothing more to read here.
				break
			}
			if opt == target {
				count++
			}
		}
	}
	return count
}

// hasRawToken reports whether an exact token appears before "--".
func (a *Application) hasRawToken(args []string, token string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == token {
			return true
		}
	}
	return false
}

// commandName returns the first token that is neither an option nor the
// value of a global option, or "" (Symfony: ArgvInput::getFirstArgument()).
func (a *Application) commandName(args []string) string {
	skip := false
	for i, token := range args {
		if skip {
			skip = false
			continue
		}
		if token == "" || token[0] != '-' || token == "-" {
			return token
		}
		if token == "--" || strings.Contains(token, "=") || i+1 >= len(args) {
			continue
		}
		if next := args[i+1]; next != "" && next[0] == '-' {
			continue // the next token cannot be a value
		}
		var opt *Option
		if strings.HasPrefix(token, "--") {
			opt = a.def.optIndex[token[2:]]
		} else {
			// In a set of short flags only the last one can take the next
			// token as its value.
			cluster := token[1:]
			for j, r := range cluster {
				candidate := a.def.shortcuts[string(r)]
				if candidate == nil {
					break
				}
				if candidate.AcceptsValue() {
					if j+len(string(r)) == len(cluster) {
						opt = candidate
					}
					break
				}
			}
		}
		skip = opt != nil && opt.AcceptsValue()
	}
	return ""
}

// mergedDefinition returns the definition the input of a command is parsed
// against: the optional "command" argument and the command arguments, then
// the command options followed by the global ones (Symfony:
// Command::mergeApplicationDefinition()).
func (a *Application) mergedDefinition(cmd *Definition, commandArg *Argument) (*Definition, error) {
	merged := &Definition{
		name:        cmd.name,
		description: cmd.description,
		help:        cmd.help,
		aliases:     cmd.aliases,
		hidden:      cmd.hidden,
		argIndex:    make(map[string]*Argument),
	}
	// The ordering rules of AddArgument do not apply across the two
	// definitions, so the arguments are appended directly.
	arguments := cmd.arguments
	if commandArg != nil {
		arguments = append([]*Argument{commandArg}, arguments...)
	}
	for _, arg := range arguments {
		if merged.argIndex[arg.name] != nil {
			return nil, fmt.Errorf("The \"%s\" command cannot use the reserved argument name \"%s\".", cmd.name, arg.name)
		}
		merged.arguments = append(merged.arguments, arg)
		merged.argIndex[arg.name] = arg
	}
	for _, opt := range cmd.options {
		if err := merged.addOption(opt); err != nil {
			return nil, err
		}
	}
	for _, opt := range a.def.options {
		if err := merged.addOption(opt); err != nil {
			return nil, fmt.Errorf("The \"%s\" command conflicts with a global option: %w", cmd.name, err)
		}
	}
	return merged, nil
}

// runCommand parses args for one command and executes it. commandArg is nil
// when args do not start with a command name (CommandTester).
func (a *Application) runCommand(ctx context.Context, reg *registration, args []string, rio *runIO, commandArg *Argument) (int, error) {
	out := rio.out
	merged, err := a.mergedDefinition(reg.def, commandArg)
	if err != nil {
		return a.finish(out, err, "")
	}
	synopsis := reg.def.Synopsis()
	in, err := parseInput(merged, args)
	if err != nil {
		return a.finish(out, err, synopsis)
	}
	if commandArg != nil {
		in.arguments[commandArgument] = []string{reg.def.name}
	}
	in.SetInteractive(rio.interactive)
	in.SetStream(rio.stdin)
	in.ctx = ctx

	err = protect(func() error {
		if cmd, ok := reg.cmd.(Initializer); ok {
			if err := cmd.Initialize(ctx, in, out); err != nil {
				return err
			}
		}
		if cmd, ok := reg.cmd.(Interactor); ok && in.IsInteractive() {
			if err := cmd.Interact(ctx, in, out); err != nil {
				return err
			}
		}
		if err := in.Validate(); err != nil {
			return err
		}
		return reg.cmd.Execute(ctx, in, out)
	})
	return a.finish(out, err, synopsis)
}

// protect runs fn and turns a panic into a *PanicError.
func protect(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return fn()
}

// finish renders err, if any, and maps it to an exit status. The synopsis is
// only shown for input errors.
func (a *Application) finish(out *Output, err error, synopsis string) (int, error) {
	if err == nil {
		return ExitSuccess, nil
	}
	if exit, ok := err.(*ExitError); ok && exit.Err == nil {
		// Exit(n): the command already said everything it wanted to.
		return clampExitCode(exit.Code), err
	}
	var inputErr *InputError
	if !errors.As(err, &inputErr) {
		synopsis = ""
	}
	renderError(out, err, synopsis)

	code := ExitFailure
	var exit *ExitError
	if errors.As(err, &exit) && exit.Code != 0 {
		code = clampExitCode(exit.Code)
	}
	return code, err
}

func clampExitCode(code int) int {
	switch {
	case code < 0:
		return ExitFailure
	case code > 255:
		return 255
	}
	return code
}

// renderError writes err as a Symfony-style error block on the error output,
// whatever the verbosity (Symfony: Application::renderThrowable()).
func renderError(out *Output, err error, synopsis string) {
	errOut := out.ErrorOutput()
	verbose := out.IsVerbose()

	shown := err
	if exit, ok := err.(*ExitError); ok && exit.Err != nil {
		shown = exit.Err
	}
	message := strings.TrimSpace(strings.ReplaceAll(shown.Error(), "\t", "    "))

	title := ""
	length := 0
	if message == "" || verbose {
		title = fmt.Sprintf("  [%T]  ", shown)
		length = Width(title)
	}
	var lines []string
	if message != "" {
		lines = wrapText(message, errOut.Width()-5, Width, true)
		for _, line := range lines {
			length = max(length, Width(line)+4)
		}
	}

	empty := "<error>" + strings.Repeat(" ", length) + "</error>"
	block := []string{"", empty}
	if title != "" {
		block = append(block, "<error>"+Escape(padRight(title, length))+"</error>")
	}
	for _, line := range lines {
		block = append(block, "<error>  "+Escape(line)+strings.Repeat(" ", length-Width(line)-2)+"</error>")
	}
	block = append(block, empty, "")
	errOut.WritelnAt(VerbosityQuiet, block...)

	if verbose {
		var chain []string
		walkErrorChain(shown, 0, func(e error, depth int) {
			first, _, _ := strings.Cut(e.Error(), "\n")
			chain = append(chain, strings.Repeat("  ", depth+1)+Escape(fmt.Sprintf("%T: %s", e, first)))
		})
		if len(chain) > 1 {
			errOut.WritelnAt(VerbosityQuiet, "<comment>Error chain:</comment>")
			errOut.WritelnAt(VerbosityQuiet, chain...)
			errOut.WritelnAt(VerbosityQuiet, "")
		}
		var panicErr *PanicError
		if errors.As(err, &panicErr) && len(panicErr.Stack) > 0 {
			errOut.WritelnAt(VerbosityQuiet, "<comment>Stack trace:</comment>")
			for _, line := range strings.Split(strings.TrimRight(string(panicErr.Stack), "\n"), "\n") {
				errOut.WritelnAt(VerbosityQuiet, " "+Escape(strings.ReplaceAll(line, "\t", "    ")))
			}
			errOut.WritelnAt(VerbosityQuiet, "")
		}
	}

	if synopsis != "" {
		errOut.WritelnAt(VerbosityQuiet, "<info>"+Escape(synopsis)+"</info>", "")
	}
}

// walkErrorChain visits err and everything it wraps, depth first.
func walkErrorChain(err error, depth int, visit func(err error, depth int)) {
	const maxDepth = 32
	if err == nil || depth > maxDepth {
		return
	}
	visit(err, depth)
	switch wrapper := err.(type) {
	case interface{ Unwrap() error }:
		walkErrorChain(wrapper.Unwrap(), depth+1, visit)
	case interface{ Unwrap() []error }:
		for _, inner := range wrapper.Unwrap() {
			walkErrorChain(inner, depth+1, visit)
		}
	}
}
