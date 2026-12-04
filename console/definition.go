package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ArgumentMode describes how an argument behaves. Modes are bit flags and
// mirror Symfony's InputArgument::REQUIRED, OPTIONAL and IS_ARRAY.
type ArgumentMode int

const (
	// ArgRequired marks an argument that must be given (InputArgument::REQUIRED).
	ArgRequired ArgumentMode = 1 << iota
	// ArgOptional marks an argument that may be omitted (InputArgument::OPTIONAL).
	// It is the default when neither ArgRequired nor ArgOptional is set.
	ArgOptional
	// ArgIsArray marks an argument that swallows every remaining token
	// (InputArgument::IS_ARRAY). It must be the last argument.
	ArgIsArray
)

// OptionMode describes how an option behaves. Modes are bit flags and mirror
// Symfony's InputOption::VALUE_* constants.
type OptionMode int

const (
	// ValueNone is a flag that takes no value, e.g. --force (VALUE_NONE).
	// It is the default when no mode is set.
	ValueNone OptionMode = 1 << iota
	// ValueRequired is an option whose value is mandatory, e.g. --env=prod
	// (VALUE_REQUIRED).
	ValueRequired
	// ValueOptional is an option that may be given with or without a value,
	// e.g. --format or --format=json (VALUE_OPTIONAL).
	ValueOptional
	// ValueIsArray is an option that may be repeated, e.g. --tag=a --tag=b
	// (VALUE_IS_ARRAY). It must be combined with ValueRequired or ValueOptional.
	ValueIsArray
	// ValueNegatable is a flag that also accepts its --no-<name> form, e.g.
	// --ansi / --no-ansi (VALUE_NEGATABLE).
	ValueNegatable
)

// Argument is a positional argument of a command (Symfony: InputArgument).
type Argument struct {
	name        string
	description string
	mode        ArgumentMode
	def         any // nil, string or []string
	rawDefault  any // default as given by the developer, for display
}

// Name returns the argument name.
func (a *Argument) Name() string { return a.name }

// Description returns the argument description.
func (a *Argument) Description() string { return a.description }

// IsRequired reports whether the argument must be given.
func (a *Argument) IsRequired() bool { return a.mode&ArgRequired != 0 }

// IsArray reports whether the argument collects every remaining token.
func (a *Argument) IsArray() bool { return a.mode&ArgIsArray != 0 }

// Default returns the default value: nil when there is none, a string, or a
// []string for array arguments.
func (a *Argument) Default() any { return cloneDefault(a.def) }

// Option is a named option of a command (Symfony: InputOption).
type Option struct {
	name        string
	shortcut    string // "v|vv|vvv" form, without leading dashes
	description string
	mode        OptionMode
	def         any // nil, string, []string, or bool for negatable options
	rawDefault  any
}

// Name returns the option name without the leading dashes.
func (o *Option) Name() string { return o.name }

// Shortcut returns the option shortcut(s) without the leading dash. Several
// shortcuts are separated by "|", e.g. "v|vv|vvv".
func (o *Option) Shortcut() string { return o.shortcut }

// Description returns the option description.
func (o *Option) Description() string { return o.description }

// AcceptsValue reports whether the option takes a value (ValueRequired or
// ValueOptional).
func (o *Option) AcceptsValue() bool { return o.mode&(ValueRequired|ValueOptional) != 0 }

// IsValueRequired reports whether the option value is mandatory.
func (o *Option) IsValueRequired() bool { return o.mode&ValueRequired != 0 }

// IsValueOptional reports whether the option value may be omitted.
func (o *Option) IsValueOptional() bool { return o.mode&ValueOptional != 0 }

// IsArray reports whether the option may be repeated.
func (o *Option) IsArray() bool { return o.mode&ValueIsArray != 0 }

// IsNegatable reports whether the option also accepts its --no-<name> form.
func (o *Option) IsNegatable() bool { return o.mode&ValueNegatable != 0 }

// Default returns the default value: nil when there is none, a string, a
// []string for array options, or a bool for negatable options.
func (o *Option) Default() any { return cloneDefault(o.def) }

func (o *Option) shortcuts() []string {
	if o.shortcut == "" {
		return nil
	}
	return strings.Split(o.shortcut, "|")
}

func cloneDefault(v any) any {
	if list, ok := v.([]string); ok {
		return append([]string(nil), list...)
	}
	return v
}

// Definition describes a command: its name, description, help, aliases and
// the arguments and options it accepts. It merges what Symfony splits between
// Command metadata and InputDefinition. The zero value is ready to use.
//
// The Add and Set methods are chainable. They panic on definitions that can
// never work (duplicate names, a required argument after an optional one,
// ...) because those are programmer errors caught the first time the program
// starts, exactly where Symfony throws a LogicException.
type Definition struct {
	name        string
	description string
	help        string
	aliases     []string
	hidden      bool

	arguments []*Argument
	options   []*Option

	argIndex  map[string]*Argument
	optIndex  map[string]*Option
	shortcuts map[string]*Option
	negations map[string]*Option // "no-ansi" => ansi option
}

// NewDefinition returns an empty definition.
func NewDefinition() *Definition { return &Definition{} }

// SetName sets the command name, e.g. "app:create-user". The namespace is the
// part before the last colon. It panics when the name is empty or has empty
// segments (Symfony: Command::setName()).
func (d *Definition) SetName(name string) *Definition {
	if !validCommandName(name) {
		panic(fmt.Sprintf("console: Command name %q is invalid.", name))
	}
	d.name = name
	return d
}

// SetDescription sets the one-line description shown by the list command.
func (d *Definition) SetDescription(s string) *Definition {
	d.description = s
	return d
}

// SetHelp sets the long help text shown by the help command. The placeholders
// %command.name% and %command.full_name% are replaced as in Symfony.
func (d *Definition) SetHelp(s string) *Definition {
	d.help = s
	return d
}

// SetAliases replaces the alternative names of the command. It panics on an
// invalid alias.
func (d *Definition) SetAliases(aliases ...string) *Definition {
	for _, alias := range aliases {
		if !validCommandName(alias) {
			panic(fmt.Sprintf("console: Command name %q is invalid.", alias))
		}
	}
	d.aliases = append([]string(nil), aliases...)
	return d
}

// SetHidden hides the command from the list command. A hidden command can
// still be run by its exact name.
func (d *Definition) SetHidden(hidden bool) *Definition {
	d.hidden = hidden
	return d
}

// AddArgument declares a positional argument (Symfony: addArgument()).
//
// A zero mode means ArgOptional. At most one default value may be given for
// an optional argument; for an ArgIsArray argument the defaults are the
// variadic values (strings and []string are flattened). Non-string defaults
// are converted with fmt.Sprint.
//
// It panics when the name is empty or already used, when a required argument
// follows an optional one, when an argument follows an array argument, or
// when a default is given to a required argument.
func (d *Definition) AddArgument(name string, mode ArgumentMode, description string, defaultValue ...any) *Definition {
	arg, err := newArgument(name, mode, description, defaultValue)
	if err == nil {
		err = d.addArgument(arg)
	}
	if err != nil {
		panic("console: " + err.Error())
	}
	return d
}

// AddOption declares an option (Symfony: addOption()).
//
// The name and shortcut may be given with or without their leading dashes.
// Several shortcuts are separated by "|" ("v|vv|vvv"). A zero mode means
// ValueNone. Defaults follow the same rules as AddArgument; a ValueNegatable
// option only accepts a bool default.
//
// It panics when the name is empty, when the name or a shortcut is already
// used, or when the mode combination is impossible (ValueIsArray without a
// value, ValueNegatable with a value, a default on a ValueNone option).
func (d *Definition) AddOption(name, shortcut string, mode OptionMode, description string, defaultValue ...any) *Definition {
	opt, err := newOption(name, shortcut, mode, description, defaultValue)
	if err == nil {
		err = d.addOption(opt)
	}
	if err != nil {
		panic("console: " + err.Error())
	}
	return d
}

// Name returns the command name.
func (d *Definition) Name() string { return d.name }

// Namespace returns the part of the name before the last colon, or "" for a
// command without namespace.
func (d *Definition) Namespace() string { return extractNamespace(d.name, 0) }

// Description returns the one-line description.
func (d *Definition) Description() string { return d.description }

// Help returns the raw help text, placeholders included.
func (d *Definition) Help() string { return d.help }

// Aliases returns a copy of the command aliases.
func (d *Definition) Aliases() []string { return append([]string(nil), d.aliases...) }

// Hidden reports whether the command is hidden from the list command.
func (d *Definition) Hidden() bool { return d.hidden }

// Arguments returns the arguments in declaration order.
func (d *Definition) Arguments() []*Argument { return append([]*Argument(nil), d.arguments...) }

// Options returns the options in declaration order.
func (d *Definition) Options() []*Option { return append([]*Option(nil), d.options...) }

// Argument returns the argument with the given name, or nil.
func (d *Definition) Argument(name string) *Argument { return d.argIndex[name] }

// Option returns the option with the given name (without dashes), or nil.
func (d *Definition) Option(name string) *Option { return d.optIndex[name] }

// HasArgument reports whether an argument with that name is declared.
func (d *Definition) HasArgument(name string) bool { return d.argIndex[name] != nil }

// HasOption reports whether an option with that name is declared.
func (d *Definition) HasOption(name string) bool { return d.optIndex[name] != nil }

// Synopsis returns the full usage line of the command, e.g.
//
//	app:create-user [-a|--admin] [--] <email>
//
// It is the equivalent of Command::getSynopsis(false).
func (d *Definition) Synopsis() string { return d.synopsis(false) }

// ShortSynopsis returns the usage line with the options collapsed into
// "[options]", as shown by the help command (Command::getSynopsis(true)).
func (d *Definition) ShortSynopsis() string { return d.synopsis(true) }

func (d *Definition) synopsis(short bool) string {
	var elements []string
	if short && len(d.options) > 0 {
		elements = append(elements, "[options]")
	} else if !short {
		for _, opt := range d.options {
			value := ""
			if opt.AcceptsValue() {
				value = " " + strings.ToUpper(opt.name)
				if opt.IsValueOptional() {
					value = " [" + strings.ToUpper(opt.name) + "]"
				}
			}
			shortcut := ""
			if opt.shortcut != "" {
				shortcut = "-" + opt.shortcut + "|"
			}
			negation := ""
			if opt.IsNegatable() {
				negation = "|--no-" + opt.name
			}
			elements = append(elements, "["+shortcut+"--"+opt.name+value+negation+"]")
		}
	}
	if len(elements) > 0 && len(d.arguments) > 0 {
		elements = append(elements, "[--]")
	}
	tail := ""
	for _, arg := range d.arguments {
		element := "<" + arg.name + ">"
		if arg.IsArray() {
			element += "..."
		}
		if !arg.IsRequired() {
			element = "[" + element
			tail += "]"
		}
		elements = append(elements, element)
	}
	return strings.TrimSpace(d.name + " " + strings.Join(elements, " ") + tail)
}

func newArgument(name string, mode ArgumentMode, description string, defaults []any) (*Argument, error) {
	if name == "" {
		return nil, errors.New("An argument name cannot be empty.")
	}
	if mode < 0 || mode > ArgRequired|ArgOptional|ArgIsArray {
		return nil, fmt.Errorf("Argument mode \"%d\" is not valid.", int(mode))
	}
	if mode&(ArgRequired|ArgOptional) == 0 {
		mode |= ArgOptional
	}
	arg := &Argument{name: name, description: description, mode: mode}
	norm, raw, ok, err := normalizeDefault(defaults, arg.IsArray())
	if err != nil {
		return nil, fmt.Errorf("Invalid default value for the %q argument: %w", name, err)
	}
	if ok {
		if arg.IsRequired() {
			return nil, fmt.Errorf("Cannot set a default value for the required %q argument.", name)
		}
		arg.def, arg.rawDefault = norm, raw
	}
	return arg, nil
}

func newOption(name, shortcut string, mode OptionMode, description string, defaults []any) (*Option, error) {
	name = strings.TrimPrefix(name, "--")
	if name == "" {
		return nil, errors.New("An option name cannot be empty.")
	}
	if mode < 0 || mode >= ValueNegatable<<1 {
		return nil, fmt.Errorf("Option mode \"%d\" is not valid.", int(mode))
	}
	if mode == 0 {
		mode = ValueNone
	}
	var shortcuts []string
	for _, s := range strings.Split(shortcut, "|") {
		if s = strings.TrimLeft(strings.TrimSpace(s), "-"); s != "" {
			shortcuts = append(shortcuts, s)
		}
	}
	opt := &Option{name: name, shortcut: strings.Join(shortcuts, "|"), description: description, mode: mode}
	if opt.IsArray() && !opt.AcceptsValue() {
		return nil, fmt.Errorf("Impossible to have the %q option in ValueIsArray mode if it does not accept a value.", name)
	}
	if opt.IsNegatable() && opt.AcceptsValue() {
		return nil, fmt.Errorf("Impossible to have the %q option in ValueNegatable mode if it also accepts a value.", name)
	}
	norm, raw, ok, err := normalizeDefault(defaults, opt.IsArray())
	if err != nil {
		return nil, fmt.Errorf("Invalid default value for the %q option: %w", "--"+name, err)
	}
	if !ok {
		return opt, nil
	}
	switch {
	case opt.IsNegatable():
		b, isBool := raw.(bool)
		if !isBool {
			return nil, fmt.Errorf("The default value of the negatable %q option must be a bool.", "--"+name)
		}
		opt.def, opt.rawDefault = b, b
	case !opt.AcceptsValue():
		return nil, fmt.Errorf("Cannot set a default value for the %q option in ValueNone mode.", "--"+name)
	default:
		opt.def, opt.rawDefault = norm, raw
	}
	return opt, nil
}

// normalizeDefault turns the variadic default of AddArgument / AddOption into
// its stored form: a string, or a []string for array values.
func normalizeDefault(values []any, array bool) (norm, raw any, ok bool, err error) {
	if len(values) == 0 || (len(values) == 1 && values[0] == nil) {
		return nil, nil, false, nil
	}
	if array {
		list := []string{}
		for _, v := range values {
			switch t := v.(type) {
			case nil:
			case []string:
				list = append(list, t...)
			default:
				list = append(list, fmt.Sprint(t))
			}
		}
		return list, list, true, nil
	}
	if len(values) > 1 {
		return nil, nil, false, fmt.Errorf("expected a single value, got %d", len(values))
	}
	if _, isList := values[0].([]string); isList {
		return nil, nil, false, errors.New("a list is only allowed for array values")
	}
	return fmt.Sprint(values[0]), values[0], true, nil
}

func (d *Definition) addArgument(arg *Argument) error {
	if d.argIndex[arg.name] != nil {
		return fmt.Errorf("An argument with name %q already exists.", arg.name)
	}
	if n := len(d.arguments); n > 0 {
		last := d.arguments[n-1]
		if last.IsArray() {
			return fmt.Errorf("Cannot add the argument %q after the array argument %q.", arg.name, last.name)
		}
		if arg.IsRequired() && !last.IsRequired() {
			return fmt.Errorf("Cannot add a required argument %q after an optional one %q.", arg.name, last.name)
		}
	}
	if d.argIndex == nil {
		d.argIndex = make(map[string]*Argument)
	}
	d.arguments = append(d.arguments, arg)
	d.argIndex[arg.name] = arg
	return nil
}

func (d *Definition) addOption(opt *Option) error {
	if d.optIndex[opt.name] != nil || d.negations[opt.name] != nil {
		return fmt.Errorf("An option named %q already exists.", opt.name)
	}
	if opt.IsNegatable() && d.optIndex["no-"+opt.name] != nil {
		return fmt.Errorf("An option named %q already exists.", "no-"+opt.name)
	}
	seen := make(map[string]bool)
	for _, s := range opt.shortcuts() {
		if d.shortcuts[s] != nil || seen[s] {
			return fmt.Errorf("An option with shortcut %q already exists.", s)
		}
		seen[s] = true
	}
	if d.optIndex == nil {
		d.optIndex = make(map[string]*Option)
		d.shortcuts = make(map[string]*Option)
		d.negations = make(map[string]*Option)
	}
	d.options = append(d.options, opt)
	d.optIndex[opt.name] = opt
	for _, s := range opt.shortcuts() {
		d.shortcuts[s] = opt
	}
	if opt.IsNegatable() {
		d.negations["no-"+opt.name] = opt
	}
	return nil
}

// copyFrom replaces d with a copy of src. Arguments and options are immutable
// once created, so they are shared.
func (d *Definition) copyFrom(src *Definition) {
	*d = Definition{
		name:        src.name,
		description: src.description,
		help:        src.help,
		aliases:     append([]string(nil), src.aliases...),
		hidden:      src.hidden,
	}
	for _, arg := range src.arguments {
		// Cannot fail: src was built through the same checks.
		_ = d.addArgument(arg)
	}
	for _, opt := range src.options {
		_ = d.addOption(opt)
	}
}

// validCommandName mirrors Symfony's /^[^:]++(:[^:]++)*$/.
func validCommandName(name string) bool {
	if name == "" {
		return false
	}
	for _, part := range strings.Split(name, ":") {
		if part == "" {
			return false
		}
	}
	return true
}

// extractNamespace returns the namespace part of a command name, optionally
// limited to its first limit segments (Symfony: Application::extractNamespace).
func extractNamespace(name string, limit int) string {
	parts := strings.Split(name, ":")
	parts = parts[:len(parts)-1]
	if limit > 0 && len(parts) > limit {
		parts = parts[:limit]
	}
	return strings.Join(parts, ":")
}

// formatDefault renders a default value the way Symfony's descriptors do
// (JSON without escaped slashes or unicode).
func formatDefault(raw any) string {
	switch v := raw.(type) {
	case string:
		return jsonString(v)
	case []string:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = jsonString(s)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case bool:
		return strconv.FormatBool(v)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(v)
	default:
		return jsonString(fmt.Sprint(v))
	}
}

func jsonString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return strconv.Quote(s)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
