package console

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ErrMissingInput is returned by the question methods of [Style] when the
// input stream ends before an answer could be read (Symfony:
// MissingInputException, "Aborted.").
var ErrMissingInput = errors.New("Aborted.")

// Input holds the arguments and options of one command execution, parsed
// against the command definition merged with the application's global
// options (Symfony: ArgvInput).
//
// Asking for an argument or option that is not part of the definition is a
// programmer error and panics, where Symfony throws an
// InvalidArgumentException. An Input is not safe for concurrent use.
type Input struct {
	def         *Definition
	raw         []string
	arguments   map[string][]string
	options     map[string]*optionValue
	interactive bool
	reader      *bufio.Reader
	stream      io.Reader
	ctx         context.Context // context of the run, nil outside an Application
}

// optionValue is the state of an option given on the command line.
type optionValue struct {
	values []string // values of an option accepting a value
	flag   bool     // state of a ValueNone / ValueNegatable option
}

// NewInput parses args (without the program name) against def and validates
// that every required argument is present. Use it to build an input outside
// of an [Application], for example in tests. The returned input is not
// interactive and has no stream: see SetInteractive and SetStream.
//
// Errors are *[InputError] values carrying Symfony's messages.
func NewInput(def *Definition, args []string) (*Input, error) {
	in, err := parseInput(def, args)
	if err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	return in, nil
}

// parseInput binds args to def without checking required arguments.
func parseInput(def *Definition, args []string) (*Input, error) {
	if def == nil {
		def = NewDefinition()
	}
	in := &Input{
		def:       def,
		raw:       append([]string(nil), args...),
		arguments: make(map[string][]string),
		options:   make(map[string]*optionValue),
	}
	p := &argvParser{in: in, rest: in.raw}
	if err := p.parse(); err != nil {
		return nil, err
	}
	return in, nil
}

// Validate reports the required arguments that are still missing, with
// Symfony's message: Not enough arguments (missing: "email").
func (in *Input) Validate() error {
	var missing []string
	for _, arg := range in.def.arguments {
		if _, given := in.arguments[arg.name]; !given && arg.IsRequired() {
			missing = append(missing, arg.name)
		}
	}
	if len(missing) > 0 {
		return NewInputError("Not enough arguments (missing: \"%s\").", strings.Join(missing, ", "))
	}
	return nil
}

// Args returns a copy of the raw command-line tokens the input was built
// from.
func (in *Input) Args() []string { return append([]string(nil), in.raw...) }

// Definition returns the definition the input was parsed against.
func (in *Input) Definition() *Definition { return in.def }

// Argument returns the value of an argument, its default, or "" when it was
// not given and has no default. For an ArgIsArray argument the values are
// joined with a space; use ArgumentArray instead.
func (in *Input) Argument(name string) string {
	return strings.Join(in.ArgumentArray(name), " ")
}

// ArgumentArray returns the values of an ArgIsArray argument, or its default.
// For a scalar argument it returns a slice of zero or one element.
func (in *Input) ArgumentArray(name string) []string {
	arg := in.mustArgument(name)
	if values, given := in.arguments[name]; given {
		return append([]string(nil), values...)
	}
	switch def := arg.def.(type) {
	case string:
		return []string{def}
	case []string:
		return append([]string(nil), def...)
	}
	return nil
}

// HasArgument reports whether the definition declares an argument with that
// name, like Symfony's InputInterface::hasArgument(). It does not tell
// whether the argument was given on the command line.
func (in *Input) HasArgument(name string) bool { return in.def.HasArgument(name) }

// HasOption reports whether the definition declares an option with that name
// (InputInterface::hasOption()). Use OptionGiven to know whether it was
// passed.
func (in *Input) HasOption(name string) bool {
	name = strings.TrimPrefix(name, "--")
	return in.def.HasOption(name) || in.def.negations[name] != nil
}

// SetArgument sets the value of an argument, typically from an [Interactor]
// that asked for a missing value. Several values may be given for an
// ArgIsArray argument.
func (in *Input) SetArgument(name string, values ...string) {
	arg := in.mustArgument(name)
	if !arg.IsArray() && len(values) > 1 {
		panic(fmt.Sprintf("console: The %q argument does not accept several values.", name))
	}
	in.arguments[name] = append([]string(nil), values...)
}

// Option returns the value of an option, its default, or "" when it is absent
// and has no default. An option given without a value (ValueOptional) also
// returns "": use OptionGiven to tell the two apart. For a flag it returns
// "1" or ""; for a ValueIsArray option the values are joined with a comma.
func (in *Input) Option(name string) string {
	opt := in.mustOption(name)
	if !opt.AcceptsValue() {
		if in.OptionBool(name) {
			return "1"
		}
		return ""
	}
	if opt.IsArray() {
		return strings.Join(in.OptionArray(name), ",")
	}
	if given := in.options[opt.name]; given != nil {
		if len(given.values) > 0 {
			return given.values[len(given.values)-1]
		}
		return ""
	}
	if def, ok := opt.def.(string); ok {
		return def
	}
	return ""
}

// OptionBool returns the state of a ValueNone or ValueNegatable option:
// true for --foo, false for --no-foo, and the default (false unless declared
// otherwise) when absent. The negated name is accepted too:
// OptionBool("no-ansi") is true only when --no-ansi was given.
//
// For an option accepting a value it returns true when the option was given
// without a value or with a truthy one ("1", "true", "yes", "on", ...).
func (in *Input) OptionBool(name string) bool {
	name = strings.TrimPrefix(name, "--")
	if base := in.def.negations[name]; base != nil && in.def.optIndex[name] == nil {
		given := in.options[base.name]
		return given != nil && !given.flag
	}
	opt := in.mustOption(name)
	given := in.options[opt.name]
	if !opt.AcceptsValue() {
		if given != nil {
			return given.flag
		}
		def, _ := opt.def.(bool)
		return def
	}
	if given != nil {
		if len(given.values) == 0 {
			return true
		}
		return truthy(given.values[len(given.values)-1])
	}
	def, _ := opt.def.(string)
	return truthy(def)
}

// OptionInt returns the value of an option as an int. It returns 0 without
// error when the option is absent and has no default, and an *[InputError]
// when the value is not an integer.
func (in *Input) OptionInt(name string) (int, error) {
	value := in.Option(name)
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, NewInputError("The \"--%s\" option expects an integer, got \"%s\".", in.mustOption(name).name, value)
	}
	return n, nil
}

// OptionArray returns the values of a ValueIsArray option, or its default.
// For a scalar option it returns a slice of zero or one element.
func (in *Input) OptionArray(name string) []string {
	opt := in.mustOption(name)
	if !opt.AcceptsValue() {
		return nil
	}
	if given := in.options[opt.name]; given != nil {
		return append([]string(nil), given.values...)
	}
	switch def := opt.def.(type) {
	case string:
		return []string{def}
	case []string:
		return append([]string(nil), def...)
	}
	return nil
}

// OptionGiven reports whether the option was passed on the command line (or
// set with SetOption), regardless of its default. For a negatable option both
// --foo and --no-foo count; OptionGiven("no-foo") is true only for --no-foo.
func (in *Input) OptionGiven(name string) bool {
	name = strings.TrimPrefix(name, "--")
	if base := in.def.negations[name]; base != nil && in.def.optIndex[name] == nil {
		given := in.options[base.name]
		return given != nil && !given.flag
	}
	return in.options[in.mustOption(name).name] != nil
}

// SetOption sets an option as if it had been passed on the command line. For
// a flag, call it without value (true) or with "false" / "0" (false). Several
// values may be given for a ValueIsArray option.
func (in *Input) SetOption(name string, values ...string) {
	opt := in.mustOption(name)
	if !opt.AcceptsValue() {
		flag := true
		if len(values) > 0 {
			flag = truthy(values[len(values)-1])
		}
		in.options[opt.name] = &optionValue{flag: flag}
		return
	}
	if !opt.IsArray() && len(values) > 1 {
		panic(fmt.Sprintf("console: The %q option does not accept several values.", "--"+opt.name))
	}
	in.options[opt.name] = &optionValue{values: append([]string(nil), values...)}
}

// IsInteractive reports whether questions may be asked. Inside an
// [Application] it is false with -n / --no-interaction, with -q, or when the
// standard input is not a terminal.
func (in *Input) IsInteractive() bool { return in.interactive }

// SetInteractive enables or disables interactivity.
func (in *Input) SetInteractive(interactive bool) { in.interactive = interactive }

// SetStream sets the reader answers to questions are read from (Symfony:
// StreamableInputInterface::setStream()).
func (in *Input) SetStream(r io.Reader) {
	in.stream = r
	in.reader = nil
	if r != nil {
		in.reader = bufio.NewReader(r)
	}
}

// Stream returns the reader set with SetStream, or nil: the standard input
// inside an [Application]. Questions read it through a buffer, so a command
// should not both ask questions and consume the stream itself.
func (in *Input) Stream() io.Reader { return in.stream }

// readLine reads one answer from the stream, without its line ending.
func (in *Input) readLine() (string, error) {
	if in == nil || in.reader == nil {
		return "", ErrMissingInput
	}
	line, err := in.readString()
	if err != nil {
		if !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("console: reading the answer: %w", err)
		}
		if line == "" {
			return "", ErrMissingInput
		}
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readString reads the stream up to the next newline, or until the context
// of the run ends. A caller that turns SIGINT into a cancellation (see
// signal.NotifyContext) no longer gets the process killed by Ctrl-C, and a
// read on a terminal cannot be interrupted: without this a pending question
// would wait for Enter and then be answered with its default.
func (in *Input) readString() (string, error) {
	if in.ctx == nil || in.ctx.Done() == nil {
		return in.reader.ReadString('\n')
	}
	if err := in.ctx.Err(); err != nil {
		// Nothing is read after a cancellation: the read abandoned below may
		// still be using the reader.
		return "", err
	}
	type result struct {
		line string
		err  error
	}
	reader, done := in.reader, make(chan result, 1)
	go func() {
		line, err := reader.ReadString('\n')
		done <- result{line, err}
	}()
	select {
	case read := <-done:
		return read.line, read.err
	case <-in.ctx.Done():
		return "", in.ctx.Err()
	}
}

func (in *Input) mustArgument(name string) *Argument {
	arg := in.def.argIndex[name]
	if arg == nil {
		panic(fmt.Sprintf("console: The %q argument does not exist.", name))
	}
	return arg
}

func (in *Input) mustOption(name string) *Option {
	name = strings.TrimPrefix(name, "--")
	opt := in.def.optIndex[name]
	if opt == nil {
		panic(fmt.Sprintf("console: The %q option does not exist.", "--"+name))
	}
	return opt
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "0", "false", "f", "no", "n", "off":
		return false
	}
	return true
}

// argvParser is a port of Symfony's ArgvInput::parse().
type argvParser struct {
	in   *Input
	rest []string
}

func (p *argvParser) parse() error {
	parseOptions := true
	for len(p.rest) > 0 {
		token := p.rest[0]
		p.rest = p.rest[1:]
		var err error
		switch {
		case parseOptions && token == "":
			err = p.parseArgument(token)
		case parseOptions && token == "--":
			parseOptions = false
		case parseOptions && strings.HasPrefix(token, "--"):
			err = p.parseLongOption(token)
		case parseOptions && token[0] == '-' && token != "-":
			err = p.parseShortOption(token)
		default:
			err = p.parseArgument(token)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *argvParser) parseLongOption(token string) error {
	name := token[2:]
	if i := strings.IndexByte(name, '='); i >= 0 {
		return p.addLongOption(name[:i], name[i+1:], true)
	}
	return p.addLongOption(name, "", false)
}

func (p *argvParser) parseShortOption(token string) error {
	name := token[1:]
	first, size := firstRune(name)
	if len(name) == size {
		return p.addShortOption(name, "", false)
	}
	if opt := p.in.def.shortcuts[first]; opt != nil && opt.AcceptsValue() {
		// An option with a value and no space: -ovalue.
		return p.addLongOption(opt.name, name[size:], true)
	}
	return p.parseShortOptionSet(name)
}

// parseShortOptionSet handles combined flags such as -abc.
func (p *argvParser) parseShortOptionSet(name string) error {
	for i, r := range name {
		opt := p.in.def.shortcuts[string(r)]
		if opt == nil {
			return NewInputError("The \"-%s\" option does not exist.", string(r))
		}
		if opt.AcceptsValue() {
			rest := name[i+len(string(r)):]
			return p.addLongOption(opt.name, rest, rest != "")
		}
		if err := p.addLongOption(opt.name, "", false); err != nil {
			return err
		}
	}
	return nil
}

func (p *argvParser) addShortOption(shortcut, value string, hasValue bool) error {
	opt := p.in.def.shortcuts[shortcut]
	if opt == nil {
		return NewInputError("The \"-%s\" option does not exist.", shortcut)
	}
	return p.addLongOption(opt.name, value, hasValue)
}

func (p *argvParser) addLongOption(name, value string, hasValue bool) error {
	def := p.in.def
	opt := def.optIndex[name]
	if opt == nil {
		base := def.negations[name]
		if base == nil {
			return NewInputError("The \"--%s\" option does not exist.", name)
		}
		if hasValue {
			return NewInputError("The \"--%s\" option does not accept a value.", name)
		}
		p.in.options[base.name] = &optionValue{flag: false}
		return nil
	}
	if hasValue && !opt.AcceptsValue() {
		return NewInputError("The \"--%s\" option does not accept a value.", name)
	}
	if !hasValue && opt.AcceptsValue() && len(p.rest) > 0 {
		// The value may be the next token, unless it looks like an option.
		if next := p.rest[0]; next == "" || next[0] != '-' {
			value, hasValue = next, true
			p.rest = p.rest[1:]
		}
	}
	if !hasValue && opt.IsValueRequired() {
		return NewInputError("The \"--%s\" option requires a value.", name)
	}

	state := p.in.options[name]
	if state == nil || !opt.IsArray() {
		state = &optionValue{}
		p.in.options[name] = state
	}
	switch {
	case !opt.AcceptsValue():
		state.flag = true
	case hasValue:
		state.values = append(state.values, value)
	}
	return nil
}

func (p *argvParser) parseArgument(token string) error {
	def := p.in.def
	count := len(p.in.arguments)
	switch {
	case count < len(def.arguments):
		// The input is expecting another argument.
		p.in.arguments[def.arguments[count].name] = []string{token}
		return nil
	case count > 0 && count-1 < len(def.arguments) && def.arguments[count-1].IsArray():
		// The last argument is an array: append to it.
		name := def.arguments[count-1].name
		p.in.arguments[name] = append(p.in.arguments[name], token)
		return nil
	}

	// Unexpected argument. The "command" argument added by the application
	// is not something the user thinks of as an argument.
	expected := def.arguments
	command := ""
	if len(expected) > 0 && expected[0].name == commandArgument {
		command = strings.Join(p.in.arguments[commandArgument], " ")
		expected = expected[1:]
	}
	names := make([]string, len(expected))
	for i, arg := range expected {
		names[i] = arg.name
	}
	switch {
	case len(names) > 0 && command != "":
		return NewInputError("Too many arguments to \"%s\" command, expected arguments \"%s\".", command, strings.Join(names, `" "`))
	case len(names) > 0:
		return NewInputError("Too many arguments, expected arguments \"%s\".", strings.Join(names, `" "`))
	case command != "":
		return NewInputError("No arguments expected for \"%s\" command, got \"%s\".", command, token)
	default:
		return NewInputError("No arguments expected, got \"%s\".", token)
	}
}

func firstRune(s string) (string, int) {
	for _, r := range s {
		return string(r), len(string(r))
	}
	return "", 0
}

// ParameterOption returns the value of a raw option in args without parsing
// them against a definition. It is meant for the few options that must be
// read before the application is even built, such as --env (Symfony:
// ArgvInput::getParameterOption()).
//
// names are given with their dashes, e.g. []string{"--env", "-e"}. The forms
// "--env=prod", "--env prod", "-e prod" and "-eprod" are supported. Scanning
// stops at "--". defaultValue is returned when no name is found or when the
// option has no value (it is last, or followed by another option).
func ParameterOption(args []string, names []string, defaultValue string) string {
	for i, token := range args {
		if token == "--" {
			break
		}
		for _, name := range names {
			if name == "" {
				continue
			}
			if token == name {
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					return args[i+1]
				}
				return defaultValue
			}
			if value, ok := strings.CutPrefix(token, optionLeading(name)); ok {
				return value
			}
		}
	}
	return defaultValue
}

// HasParameterOption reports whether one of the raw options is present in
// args, without parsing them against a definition (Symfony:
// ArgvInput::hasParameterOption() with $onlyParams = true).
//
// names are given with their dashes. A long name matches "--name" and
// "--name=value"; a short name matches any token starting with it ("-e",
// "-eprod"). Scanning stops at "--".
func HasParameterOption(args []string, names ...string) bool {
	for _, token := range args {
		if token == "--" {
			return false
		}
		for _, name := range names {
			if name == "" {
				continue
			}
			if token == name || strings.HasPrefix(token, optionLeading(name)) {
				return true
			}
		}
	}
	return false
}

// optionLeading returns the prefix that introduces an inline value: "--env="
// for a long option, "-e" for a short one.
func optionLeading(name string) string {
	if strings.HasPrefix(name, "--") {
		return name + "="
	}
	return name
}
