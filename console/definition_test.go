package console

import (
	"reflect"
	"strings"
	"testing"
)

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("expected a panic containing %q, got none", want)
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("expected a string panic, got %T: %v", r, r)
		}
		if !strings.Contains(msg, want) {
			t.Fatalf("panic = %q, want it to contain %q", msg, want)
		}
	}()
	fn()
}

func TestModeValuesMatchSymfony(t *testing.T) {
	if ArgRequired != 1 || ArgOptional != 2 || ArgIsArray != 4 {
		t.Errorf("argument modes = %d %d %d, want 1 2 4", ArgRequired, ArgOptional, ArgIsArray)
	}
	if ValueNone != 1 || ValueRequired != 2 || ValueOptional != 4 || ValueIsArray != 8 || ValueNegatable != 16 {
		t.Errorf("option modes = %d %d %d %d %d, want 1 2 4 8 16", ValueNone, ValueRequired, ValueOptional, ValueIsArray, ValueNegatable)
	}
}

func TestDefinitionMetadata(t *testing.T) {
	def := NewDefinition().
		SetName("doctrine:migrations:migrate").
		SetDescription("Runs migrations").
		SetHelp("Long help").
		SetAliases("migrate", "d:m:m").
		SetHidden(true)

	if def.Name() != "doctrine:migrations:migrate" || def.Namespace() != "doctrine:migrations" {
		t.Errorf("name/namespace = %q / %q", def.Name(), def.Namespace())
	}
	if def.Description() != "Runs migrations" || def.Help() != "Long help" || !def.Hidden() {
		t.Errorf("unexpected metadata: %q %q %v", def.Description(), def.Help(), def.Hidden())
	}
	aliases := def.Aliases()
	if !reflect.DeepEqual(aliases, []string{"migrate", "d:m:m"}) {
		t.Errorf("aliases = %v", aliases)
	}
	aliases[0] = "mutated"
	if def.Aliases()[0] != "migrate" {
		t.Error("Aliases() must return a copy")
	}
	if got := NewDefinition().SetName("about").Namespace(); got != "" {
		t.Errorf("namespace of a global command = %q, want empty", got)
	}
}

func TestDefinitionZeroValueIsUsable(t *testing.T) {
	var def Definition
	def.SetName("x").AddArgument("a", ArgRequired, "").AddOption("o", "", ValueNone, "")
	if !def.HasArgument("a") || !def.HasOption("o") || def.HasArgument("o") || def.HasOption("a") {
		t.Error("zero-value definition did not register its argument and option")
	}
	if def.Argument("missing") != nil || def.Option("missing") != nil {
		t.Error("unknown names must return nil")
	}
}

func TestArgumentModesAndDefaults(t *testing.T) {
	def := NewDefinition().
		AddArgument("req", ArgRequired, "required").
		AddArgument("opt", 0, "zero mode is optional", "fallback").
		AddArgument("num", ArgOptional, "non-string default", 42).
		AddArgument("list", ArgIsArray, "array", "a", []string{"b", "c"})

	tests := []struct {
		name     string
		required bool
		array    bool
		def      any
	}{
		{"req", true, false, nil},
		{"opt", false, false, "fallback"},
		{"num", false, false, "42"},
		{"list", false, true, []string{"a", "b", "c"}},
	}
	for _, tt := range tests {
		arg := def.Argument(tt.name)
		if arg == nil {
			t.Fatalf("argument %q not found", tt.name)
		}
		if arg.Name() != tt.name || arg.IsRequired() != tt.required || arg.IsArray() != tt.array {
			t.Errorf("%s: required=%v array=%v", tt.name, arg.IsRequired(), arg.IsArray())
		}
		if !reflect.DeepEqual(arg.Default(), tt.def) {
			t.Errorf("%s: default = %#v, want %#v", tt.name, arg.Default(), tt.def)
		}
	}
	if len(def.Arguments()) != 4 || def.Arguments()[3].Description() != "array" {
		t.Errorf("unexpected arguments: %v", def.Arguments())
	}
	// Mutating the returned default must not affect the definition.
	def.Argument("list").Default().([]string)[0] = "mutated"
	if def.Argument("list").Default().([]string)[0] != "a" {
		t.Error("Default() must return a copy of the list")
	}
}

func TestOptionModesAndDefaults(t *testing.T) {
	def := NewDefinition().
		AddOption("--force", "-f", 0, "flag").
		AddOption("env", "e", ValueRequired, "required value", "dev").
		AddOption("format", "", ValueOptional, "optional value").
		AddOption("tag", "t", ValueRequired|ValueIsArray, "array", []string{"x"}).
		AddOption("ansi", "", ValueNegatable, "negatable", true).
		AddOption("verbose", "-v|-vv|vvv", ValueNone, "several shortcuts")

	tests := []struct {
		name                                          string
		shortcut                                      string
		accepts, required, optional, array, negatable bool
		def                                           any
	}{
		{"force", "f", false, false, false, false, false, nil},
		{"env", "e", true, true, false, false, false, "dev"},
		{"format", "", true, false, true, false, false, nil},
		{"tag", "t", true, true, false, true, false, []string{"x"}},
		{"ansi", "", false, false, false, false, true, true},
		{"verbose", "v|vv|vvv", false, false, false, false, false, nil},
	}
	for _, tt := range tests {
		opt := def.Option(tt.name)
		if opt == nil {
			t.Fatalf("option %q not found", tt.name)
		}
		if opt.Name() != tt.name || opt.Shortcut() != tt.shortcut {
			t.Errorf("%s: name=%q shortcut=%q", tt.name, opt.Name(), opt.Shortcut())
		}
		if opt.AcceptsValue() != tt.accepts || opt.IsValueRequired() != tt.required || opt.IsValueOptional() != tt.optional ||
			opt.IsArray() != tt.array || opt.IsNegatable() != tt.negatable {
			t.Errorf("%s: unexpected mode flags", tt.name)
		}
		if !reflect.DeepEqual(opt.Default(), tt.def) {
			t.Errorf("%s: default = %#v, want %#v", tt.name, opt.Default(), tt.def)
		}
	}
	if len(def.Options()) != 6 || def.Options()[0].Description() != "flag" {
		t.Errorf("unexpected options: %v", def.Options())
	}
}

func TestDefinitionPanics(t *testing.T) {
	tests := []struct {
		name string
		want string
		fn   func()
	}{
		{"empty command name", `Command name "" is invalid`, func() { NewDefinition().SetName("") }},
		{"empty name segment", `Command name "foo::bar" is invalid`, func() { NewDefinition().SetName("foo::bar") }},
		{"leading colon", `is invalid`, func() { NewDefinition().SetName(":foo") }},
		{"invalid alias", `Command name "a:" is invalid`, func() { NewDefinition().SetAliases("ok", "a:") }},
		{"empty argument name", "An argument name cannot be empty", func() { NewDefinition().AddArgument("", ArgRequired, "") }},
		{"invalid argument mode", `Argument mode "8" is not valid`, func() { NewDefinition().AddArgument("a", 8, "") }},
		{"negative argument mode", `Argument mode "-1" is not valid`, func() { NewDefinition().AddArgument("a", -1, "") }},
		{"duplicate argument", `An argument with name "a" already exists`, func() {
			NewDefinition().AddArgument("a", ArgRequired, "").AddArgument("a", ArgOptional, "")
		}},
		{"required after optional", `Cannot add a required argument "b" after an optional one "a"`, func() {
			NewDefinition().AddArgument("a", ArgOptional, "").AddArgument("b", ArgRequired, "")
		}},
		{"argument after array", `Cannot add the argument "b" after the array argument "a"`, func() {
			NewDefinition().AddArgument("a", ArgIsArray, "").AddArgument("b", ArgOptional, "")
		}},
		{"default on required argument", `Cannot set a default value for the required "a" argument`, func() {
			NewDefinition().AddArgument("a", ArgRequired, "", "x")
		}},
		{"several defaults on scalar argument", "expected a single value, got 2", func() {
			NewDefinition().AddArgument("a", ArgOptional, "", "x", "y")
		}},
		{"list default on scalar argument", "a list is only allowed for array values", func() {
			NewDefinition().AddArgument("a", ArgOptional, "", []string{"x"})
		}},
		{"empty option name", "An option name cannot be empty", func() { NewDefinition().AddOption("--", "", ValueNone, "") }},
		{"invalid option mode", `Option mode "32" is not valid`, func() { NewDefinition().AddOption("o", "", 32, "") }},
		{"duplicate option", `An option named "o" already exists`, func() {
			NewDefinition().AddOption("o", "", ValueNone, "").AddOption("o", "", ValueNone, "")
		}},
		{"duplicate shortcut", `An option with shortcut "o" already exists`, func() {
			NewDefinition().AddOption("one", "o", ValueNone, "").AddOption("other", "o", ValueNone, "")
		}},
		{"duplicate shortcut within one option", `An option with shortcut "v" already exists`, func() {
			NewDefinition().AddOption("verbose", "v|v", ValueNone, "")
		}},
		{"option clashing with a negation", `An option named "no-ansi" already exists`, func() {
			NewDefinition().AddOption("ansi", "", ValueNegatable, "").AddOption("no-ansi", "", ValueNone, "")
		}},
		{"negation clashing with an option", `An option named "no-ansi" already exists`, func() {
			NewDefinition().AddOption("no-ansi", "", ValueNone, "").AddOption("ansi", "", ValueNegatable, "")
		}},
		{"array without value", "ValueIsArray mode if it does not accept a value", func() {
			NewDefinition().AddOption("o", "", ValueIsArray, "")
		}},
		{"negatable with value", "ValueNegatable mode if it also accepts a value", func() {
			NewDefinition().AddOption("o", "", ValueNegatable|ValueRequired, "")
		}},
		{"default on flag", `Cannot set a default value for the "--o" option in ValueNone mode`, func() {
			NewDefinition().AddOption("o", "", ValueNone, "", true)
		}},
		{"non-bool default on negatable", `The default value of the negatable "--o" option must be a bool`, func() {
			NewDefinition().AddOption("o", "", ValueNegatable, "", "yes")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { mustPanic(t, tt.want, tt.fn) })
	}
}

func TestSynopsis(t *testing.T) {
	tests := []struct {
		name  string
		def   *Definition
		long  string
		short string
	}{
		{
			name:  "no input",
			def:   NewDefinition().SetName("about"),
			long:  "about",
			short: "about",
		},
		{
			name:  "arguments only",
			def:   NewDefinition().SetName("greet").AddArgument("name", ArgRequired, "").AddArgument("title", ArgOptional, ""),
			long:  "greet <name> [<title>]",
			short: "greet <name> [<title>]",
		},
		{
			name:  "options only",
			def:   NewDefinition().SetName("cache:clear").AddOption("no-warmup", "", ValueNone, ""),
			long:  "cache:clear [--no-warmup]",
			short: "cache:clear [options]",
		},
		{
			name: "everything",
			def: NewDefinition().SetName("app:run").
				AddArgument("first", ArgRequired, "").
				AddArgument("rest", ArgIsArray, "").
				AddOption("force", "f", ValueNone, "").
				AddOption("env", "e", ValueRequired, "").
				AddOption("format", "", ValueOptional, "").
				AddOption("ansi", "", ValueNegatable, "").
				AddOption("verbose", "v|vv|vvv", ValueNone, ""),
			long:  "app:run [-f|--force] [-e|--env ENV] [--format [FORMAT]] [--ansi|--no-ansi] [-v|vv|vvv|--verbose] [--] <first> [<rest>...]",
			short: "app:run [options] [--] <first> [<rest>...]",
		},
		{
			name:  "required array",
			def:   NewDefinition().SetName("rm").AddArgument("files", ArgRequired|ArgIsArray, ""),
			long:  "rm <files>...",
			short: "rm <files>...",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.def.Synopsis(); got != tt.long {
				t.Errorf("Synopsis() = %q, want %q", got, tt.long)
			}
			if got := tt.def.ShortSynopsis(); got != tt.short {
				t.Errorf("ShortSynopsis() = %q, want %q", got, tt.short)
			}
		})
	}
}

func TestFormatDefault(t *testing.T) {
	tests := []struct {
		in   any
		want string
	}{
		{"txt", `"txt"`},
		{"", `""`},
		{"a/b <é>", `"a/b <é>"`},
		{[]string{"a", "b"}, `["a","b"]`},
		{true, "true"},
		{10, "10"},
		{1.5, "1.5"},
		{struct{ A int }{1}, `"{1}"`},
	}
	for _, tt := range tests {
		if got := formatDefault(tt.in); got != tt.want {
			t.Errorf("formatDefault(%#v) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestFuncCommandConfigureCopies(t *testing.T) {
	cmd := NewCommand("app:ping", "Replies pong", noop).
		AddArgument("host", ArgOptional, "Host", "localhost").
		AddOption("count", "c", ValueRequired, "Count", 3).
		SetHelp("help").
		SetAliases("ping").
		SetHidden(true)

	first, second := NewDefinition(), NewDefinition()
	cmd.Configure(first)
	cmd.Configure(second)
	first.AddOption("extra", "", ValueNone, "")

	if second.HasOption("extra") {
		t.Error("definitions configured from the same FuncCommand must be independent")
	}
	if second.Name() != "app:ping" || second.Description() != "Replies pong" || second.Help() != "help" || !second.Hidden() {
		t.Errorf("unexpected metadata: %+v", second)
	}
	if !reflect.DeepEqual(second.Aliases(), []string{"ping"}) || !second.HasArgument("host") || second.Option("count").Default() != "3" {
		t.Errorf("unexpected input definition")
	}
	mustPanic(t, "requires a non-nil run function", func() { NewCommand("x", "", nil) })
	mustPanic(t, `Command name "" is invalid`, func() {
		NewCommand("", "", noop)
	})
}
