package console

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func inputDefinition() *Definition {
	return NewDefinition().SetName("app:test").
		AddArgument("name", ArgRequired, "The name").
		AddArgument("rest", ArgIsArray, "The rest").
		AddOption("force", "f", ValueNone, "Force").
		AddOption("yell", "y", ValueNone, "Yell").
		AddOption("env", "e", ValueRequired, "Environment", "dev").
		AddOption("format", "", ValueOptional, "Format").
		AddOption("tag", "t", ValueRequired|ValueIsArray, "Tags").
		AddOption("limit", "l", ValueRequired, "Limit").
		AddOption("ansi", "", ValueNegatable, "ANSI").
		AddOption("color", "", ValueNegatable, "Colour", true)
}

func TestInputParsing(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		check func(t *testing.T, in *Input)
	}{
		{"single argument", []string{"john"}, func(t *testing.T, in *Input) {
			if in.Argument("name") != "john" || in.ArgumentArray("rest") != nil {
				t.Errorf("name=%q rest=%v", in.Argument("name"), in.ArgumentArray("rest"))
			}
			if in.Argument("rest") != "" {
				t.Errorf("absent array argument = %q, want empty", in.Argument("rest"))
			}
		}},
		{"array argument", []string{"john", "a", "b"}, func(t *testing.T, in *Input) {
			if !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"a", "b"}) || in.Argument("rest") != "a b" {
				t.Errorf("rest=%v / %q", in.ArgumentArray("rest"), in.Argument("rest"))
			}
			if !reflect.DeepEqual(in.ArgumentArray("name"), []string{"john"}) {
				t.Errorf("ArgumentArray on a scalar = %v", in.ArgumentArray("name"))
			}
		}},
		{"long option with equals", []string{"--env=prod", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "prod" || !in.OptionGiven("env") {
				t.Errorf("env=%q given=%v", in.Option("env"), in.OptionGiven("env"))
			}
		}},
		{"long option with space", []string{"--env", "prod", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "prod" || in.Argument("name") != "john" {
				t.Errorf("env=%q name=%q", in.Option("env"), in.Argument("name"))
			}
		}},
		{"short option with space", []string{"-e", "prod", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "prod" {
				t.Errorf("env=%q", in.Option("env"))
			}
		}},
		{"short option glued", []string{"-eprod", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "prod" {
				t.Errorf("env=%q", in.Option("env"))
			}
		}},
		{"short option glued with equals sign kept", []string{"-e=prod", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "=prod" {
				t.Errorf("env=%q, want Symfony's \"=prod\"", in.Option("env"))
			}
		}},
		{"default value", []string{"john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "dev" || in.OptionGiven("env") {
				t.Errorf("env=%q given=%v", in.Option("env"), in.OptionGiven("env"))
			}
			if in.Option("format") != "" || in.Option("limit") != "" {
				t.Errorf("absent options without default must be empty")
			}
		}},
		{"empty value", []string{"--env=", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "" || !in.OptionGiven("env") || in.Argument("name") != "john" {
				t.Errorf("env=%q given=%v name=%q", in.Option("env"), in.OptionGiven("env"), in.Argument("name"))
			}
		}},
		{"combined flags", []string{"-fy", "john"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("force") || !in.OptionBool("yell") {
				t.Errorf("force=%v yell=%v", in.OptionBool("force"), in.OptionBool("yell"))
			}
			if in.Option("force") != "1" {
				t.Errorf("Option on a set flag = %q, want 1", in.Option("force"))
			}
		}},
		{"combined flags then value with space", []string{"-fe", "prod", "john"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("force") || in.Option("env") != "prod" || in.Argument("name") != "john" {
				t.Errorf("force=%v env=%q name=%q", in.OptionBool("force"), in.Option("env"), in.Argument("name"))
			}
		}},
		{"combined flags then glued value", []string{"-feprod", "john"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("force") || in.Option("env") != "prod" {
				t.Errorf("force=%v env=%q", in.OptionBool("force"), in.Option("env"))
			}
		}},
		{"flags absent", []string{"john"}, func(t *testing.T, in *Input) {
			if in.OptionBool("force") || in.OptionGiven("force") || in.Option("force") != "" {
				t.Error("absent flag must be false")
			}
		}},
		{"double dash ends options", []string{"john", "--", "--force", "-x"}, func(t *testing.T, in *Input) {
			if in.OptionBool("force") || !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"--force", "-x"}) {
				t.Errorf("force=%v rest=%v", in.OptionBool("force"), in.ArgumentArray("rest"))
			}
		}},
		{"second double dash is an argument", []string{"john", "--", "--"}, func(t *testing.T, in *Input) {
			if !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"--"}) {
				t.Errorf("rest=%v", in.ArgumentArray("rest"))
			}
		}},
		{"lone dash is an argument", []string{"-"}, func(t *testing.T, in *Input) {
			if in.Argument("name") != "-" {
				t.Errorf("name=%q", in.Argument("name"))
			}
		}},
		{"empty token is an argument", []string{"", "x"}, func(t *testing.T, in *Input) {
			if in.Argument("name") != "" || !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"x"}) {
				t.Errorf("name=%q rest=%v", in.Argument("name"), in.ArgumentArray("rest"))
			}
		}},
		{"negatable positive", []string{"--ansi", "john"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("ansi") || !in.OptionGiven("ansi") || in.OptionBool("no-ansi") || in.OptionGiven("no-ansi") {
				t.Error("--ansi must be true and --no-ansi false")
			}
		}},
		{"negatable negative", []string{"--no-ansi", "john"}, func(t *testing.T, in *Input) {
			if in.OptionBool("ansi") || !in.OptionGiven("ansi") || !in.OptionBool("no-ansi") || !in.OptionGiven("no-ansi") {
				t.Error("--no-ansi must negate ansi")
			}
			if !in.HasOption("no-ansi") || !in.HasOption("ansi") {
				t.Error("HasOption must know the negated name")
			}
		}},
		{"negatable last wins", []string{"--no-ansi", "--ansi", "john"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("ansi") {
				t.Error("the last of --no-ansi --ansi must win")
			}
		}},
		{"negatable defaults", []string{"john"}, func(t *testing.T, in *Input) {
			if in.OptionBool("ansi") || !in.OptionBool("color") || in.OptionGiven("color") {
				t.Errorf("ansi=%v color=%v", in.OptionBool("ansi"), in.OptionBool("color"))
			}
		}},
		{"negatable default overridden", []string{"--no-color", "john"}, func(t *testing.T, in *Input) {
			if in.OptionBool("color") {
				t.Error("--no-color must override the true default")
			}
		}},
		{"repeated array option", []string{"--tag=a", "-t", "b", "--tag", "c", "-td", "john"}, func(t *testing.T, in *Input) {
			if !reflect.DeepEqual(in.OptionArray("tag"), []string{"a", "b", "c", "d"}) || in.Option("tag") != "a,b,c,d" {
				t.Errorf("tag=%v / %q", in.OptionArray("tag"), in.Option("tag"))
			}
		}},
		{"array option absent", []string{"john"}, func(t *testing.T, in *Input) {
			if in.OptionArray("tag") != nil || in.OptionArray("force") != nil {
				t.Errorf("tag=%v", in.OptionArray("tag"))
			}
			if !reflect.DeepEqual(in.OptionArray("env"), []string{"dev"}) {
				t.Errorf("OptionArray on a scalar default = %v", in.OptionArray("env"))
			}
		}},
		{"optional value given without value", []string{"john", "--format"}, func(t *testing.T, in *Input) {
			if in.Option("format") != "" || !in.OptionGiven("format") || !in.OptionBool("format") {
				t.Errorf("format=%q given=%v", in.Option("format"), in.OptionGiven("format"))
			}
		}},
		{"optional value followed by an option", []string{"--format", "--force", "john"}, func(t *testing.T, in *Input) {
			if in.Option("format") != "" || !in.OptionGiven("format") || !in.OptionBool("force") {
				t.Errorf("format=%q force=%v", in.Option("format"), in.OptionBool("force"))
			}
		}},
		{"optional value given", []string{"--format=json", "john"}, func(t *testing.T, in *Input) {
			if in.Option("format") != "json" {
				t.Errorf("format=%q", in.Option("format"))
			}
		}},
		{"scalar option last wins", []string{"--env=a", "--env=b", "john"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "b" {
				t.Errorf("env=%q", in.Option("env"))
			}
		}},
		{"options after arguments", []string{"john", "a", "--force", "b"}, func(t *testing.T, in *Input) {
			if !in.OptionBool("force") || !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"a", "b"}) {
				t.Errorf("force=%v rest=%v", in.OptionBool("force"), in.ArgumentArray("rest"))
			}
		}},
		{"unicode values", []string{"--env=prôd", "jöhn"}, func(t *testing.T, in *Input) {
			if in.Option("env") != "prôd" || in.Argument("name") != "jöhn" {
				t.Errorf("env=%q name=%q", in.Option("env"), in.Argument("name"))
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, err := NewInput(inputDefinition(), tt.args)
			if err != nil {
				t.Fatalf("NewInput(%q) error: %v", tt.args, err)
			}
			tt.check(t, in)
		})
	}
}

func TestInputParsingErrors(t *testing.T) {
	noArgs := NewDefinition().SetName("x").AddOption("force", "f", ValueNone, "")
	oneArg := NewDefinition().SetName("x").AddArgument("a", ArgRequired, "").AddArgument("b", ArgOptional, "")
	twoRequired := NewDefinition().SetName("x").AddArgument("a", ArgRequired, "").AddArgument("b", ArgRequired, "")

	tests := []struct {
		name string
		def  *Definition
		args []string
		want string
	}{
		{"unknown long option", inputDefinition(), []string{"john", "--nope"}, `The "--nope" option does not exist.`},
		{"unknown long option with value", inputDefinition(), []string{"john", "--nope=1"}, `The "--nope" option does not exist.`},
		{"unknown short option", inputDefinition(), []string{"john", "-x"}, `The "-x" option does not exist.`},
		{"unknown short option in a set", inputDefinition(), []string{"john", "-fxy"}, `The "-x" option does not exist.`},
		{"unknown multibyte short option", inputDefinition(), []string{"john", "-fé"}, `The "-é" option does not exist.`},
		{"required value missing at the end", inputDefinition(), []string{"john", "--env"}, `The "--env" option requires a value.`},
		{"required value followed by an option", inputDefinition(), []string{"--env", "--force", "john"}, `The "--env" option requires a value.`},
		{"required short value missing", inputDefinition(), []string{"john", "-e"}, `The "--env" option requires a value.`},
		{"required value missing in a set", inputDefinition(), []string{"john", "-fe"}, `The "--env" option requires a value.`},
		{"flag with a value", inputDefinition(), []string{"john", "--force=1"}, `The "--force" option does not accept a value.`},
		{"flag with an empty value", inputDefinition(), []string{"john", "--force="}, `The "--force" option does not accept a value.`},
		{"negation with a value", inputDefinition(), []string{"john", "--no-ansi=1"}, `The "--no-ansi" option does not accept a value.`},
		{"negation of a plain flag", inputDefinition(), []string{"john", "--no-force"}, `The "--no-force" option does not exist.`},
		{"missing required argument", inputDefinition(), nil, `Not enough arguments (missing: "name").`},
		{"optional value swallows the argument", inputDefinition(), []string{"--format", "john"}, `Not enough arguments (missing: "name").`},
		{"several missing arguments", twoRequired, nil, `Not enough arguments (missing: "a, b").`},
		{"second argument missing", twoRequired, []string{"1"}, `Not enough arguments (missing: "b").`},
		{"too many arguments", oneArg, []string{"1", "2", "3"}, `Too many arguments, expected arguments "a" "b".`},
		{"no arguments expected", noArgs, []string{"-f", "oops"}, `No arguments expected, got "oops".`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, err := NewInput(tt.def, tt.args)
			if err == nil {
				t.Fatalf("NewInput(%q) succeeded, want error %q", tt.args, tt.want)
			}
			if in != nil {
				t.Error("a failed NewInput must not return an input")
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err.Error(), tt.want)
			}
			var inputErr *InputError
			if !errors.As(err, &inputErr) {
				t.Errorf("error type = %T, want *InputError", err)
			}
		})
	}
}

func TestInputWithCommandArgumentMessages(t *testing.T) {
	withArgs := NewDefinition().AddArgument(commandArgument, ArgRequired, "").AddArgument("a", ArgOptional, "")
	withoutArgs := NewDefinition().AddArgument(commandArgument, ArgRequired, "")

	if _, err := NewInput(withArgs, []string{"app:cmd", "1", "2"}); err == nil ||
		err.Error() != `Too many arguments to "app:cmd" command, expected arguments "a".` {
		t.Errorf("error = %v", err)
	}
	if _, err := NewInput(withoutArgs, []string{"app:cmd", "extra"}); err == nil ||
		err.Error() != `No arguments expected for "app:cmd" command, got "extra".` {
		t.Errorf("error = %v", err)
	}
}

func TestInputNilDefinition(t *testing.T) {
	in, err := NewInput(nil, nil)
	if err != nil || in.HasArgument("x") || in.HasOption("x") {
		t.Fatalf("NewInput(nil, nil) = %v, %v", in, err)
	}
	if _, err := NewInput(nil, []string{"x"}); err == nil {
		t.Error("an argument against an empty definition must fail")
	}
}

func TestInputUndefinedNamesPanic(t *testing.T) {
	in, err := NewInput(inputDefinition(), []string{"john"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		want string
		fn   func()
	}{
		{"Argument", `The "nope" argument does not exist.`, func() { in.Argument("nope") }},
		{"ArgumentArray", `The "nope" argument does not exist.`, func() { in.ArgumentArray("nope") }},
		{"SetArgument", `The "nope" argument does not exist.`, func() { in.SetArgument("nope", "x") }},
		{"Option", `The "--nope" option does not exist.`, func() { in.Option("nope") }},
		{"OptionBool", `The "--nope" option does not exist.`, func() { in.OptionBool("nope") }},
		{"OptionInt", `The "--nope" option does not exist.`, func() { _, _ = in.OptionInt("nope") }},
		{"OptionArray", `The "--nope" option does not exist.`, func() { in.OptionArray("nope") }},
		{"OptionGiven", `The "--nope" option does not exist.`, func() { in.OptionGiven("nope") }},
		{"SetOption", `The "--nope" option does not exist.`, func() { in.SetOption("nope") }},
		{"several values for a scalar argument", `The "name" argument does not accept several values.`, func() { in.SetArgument("name", "a", "b") }},
		{"several values for a scalar option", `The "--env" option does not accept several values.`, func() { in.SetOption("env", "a", "b") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { mustPanic(t, tt.want, tt.fn) })
	}
	if in.HasArgument("nope") || !in.HasArgument("rest") || in.HasOption("nope") || !in.HasOption("--env") {
		t.Error("HasArgument / HasOption must reflect the definition")
	}
}

func TestOptionInt(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    int
		wantErr string
	}{
		{"absent without default", []string{"john"}, 0, ""},
		{"integer", []string{"john", "--limit=42"}, 42, ""},
		{"negative integer", []string{"john", "--limit=-7"}, -7, ""},
		{"surrounding spaces", []string{"john", "--limit= 5 "}, 5, ""},
		{"not a number", []string{"john", "--limit=abc"}, 0, `The "--limit" option expects an integer, got "abc".`},
		{"float", []string{"john", "--limit=1.5"}, 0, `The "--limit" option expects an integer, got "1.5".`},
		{"overflow", []string{"john", "--limit=99999999999999999999"}, 0, `The "--limit" option expects an integer, got "99999999999999999999".`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, err := NewInput(inputDefinition(), tt.args)
			if err != nil {
				t.Fatal(err)
			}
			got, err := in.OptionInt("limit")
			if tt.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("OptionInt = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestOptionBoolOnValueOptions(t *testing.T) {
	tests := []struct {
		args []string
		want bool
	}{
		{[]string{"john"}, false},
		{[]string{"john", "--format"}, true},
		{[]string{"john", "--format=json"}, true},
		{[]string{"john", "--format=0"}, false},
		{[]string{"john", "--format=false"}, false},
		{[]string{"john", "--format=no"}, false},
		{[]string{"john", "--format=YES"}, true},
	}
	for _, tt := range tests {
		in, err := NewInput(inputDefinition(), tt.args)
		if err != nil {
			t.Fatal(err)
		}
		if got := in.OptionBool("format"); got != tt.want {
			t.Errorf("%q: OptionBool(format) = %v, want %v", tt.args, got, tt.want)
		}
	}
}

func TestInputSetters(t *testing.T) {
	in, err := parseInput(inputDefinition(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Validate(); err == nil {
		t.Fatal("Validate must report the missing argument")
	}
	in.SetArgument("name", "john")
	in.SetArgument("rest", "a", "b")
	if err := in.Validate(); err != nil {
		t.Fatalf("Validate after SetArgument: %v", err)
	}
	if in.Argument("name") != "john" || !reflect.DeepEqual(in.ArgumentArray("rest"), []string{"a", "b"}) {
		t.Errorf("arguments not stored")
	}

	in.SetOption("force")
	in.SetOption("yell", "false")
	in.SetOption("env", "prod")
	in.SetOption("tag", "x", "y")
	in.SetOption("color", "0")
	if !in.OptionBool("force") || in.OptionBool("yell") || !in.OptionGiven("yell") {
		t.Error("flags not stored")
	}
	if in.Option("env") != "prod" || !reflect.DeepEqual(in.OptionArray("tag"), []string{"x", "y"}) || in.OptionBool("color") {
		t.Error("values not stored")
	}

	args := in.Args()
	if len(args) != 0 || in.Definition().Name() != "app:test" {
		t.Errorf("Args() = %v, definition = %q", args, in.Definition().Name())
	}
}

func TestInputArgsIsACopy(t *testing.T) {
	raw := []string{"john", "--force"}
	in, err := NewInput(inputDefinition(), raw)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = "mutated"
	in.Args()[1] = "mutated"
	if !reflect.DeepEqual(in.Args(), []string{"john", "--force"}) {
		t.Errorf("Args() = %v", in.Args())
	}
}

func TestInputInteractivityAndStream(t *testing.T) {
	in, err := NewInput(inputDefinition(), []string{"john"})
	if err != nil {
		t.Fatal(err)
	}
	if in.IsInteractive() || in.Stream() != nil {
		t.Error("a detached input must be non-interactive and have no stream")
	}
	if _, err := in.readLine(); !errors.Is(err, ErrMissingInput) {
		t.Errorf("readLine without stream = %v, want ErrMissingInput", err)
	}

	in.SetInteractive(true)
	in.SetStream(strings.NewReader("first\r\nsecond\nlast"))
	if !in.IsInteractive() || in.Stream() == nil {
		t.Error("SetInteractive / SetStream not applied")
	}
	for _, want := range []string{"first", "second", "last"} {
		got, err := in.readLine()
		if err != nil || got != want {
			t.Errorf("readLine = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := in.readLine(); !errors.Is(err, ErrMissingInput) {
		t.Errorf("readLine at EOF = %v, want ErrMissingInput", err)
	}

	in.SetStream(failingReader{})
	if _, err := in.readLine(); err == nil || errors.Is(err, ErrMissingInput) || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("readLine on a broken stream = %v", err)
	}
	in.SetStream(nil)
	if in.Stream() != nil {
		t.Error("SetStream(nil) must clear the stream")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestParameterOption(t *testing.T) {
	names := []string{"--env", "-e"}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"absent", []string{"cache:clear"}, "dev"},
		{"nil args", nil, "dev"},
		{"long with equals", []string{"cache:clear", "--env=prod"}, "prod"},
		{"long with space", []string{"--env", "prod", "cache:clear"}, "prod"},
		{"short with space", []string{"-e", "prod"}, "prod"},
		{"short glued", []string{"-eprod"}, "prod"},
		{"empty value", []string{"--env="}, ""},
		{"first occurrence wins", []string{"--env=a", "--env=b"}, "a"},
		{"after double dash", []string{"--", "--env=prod"}, "dev"},
		{"before double dash", []string{"--env=prod", "--", "--env=test"}, "prod"},
		{"missing value at the end", []string{"--env"}, "dev"},
		{"followed by another option", []string{"--env", "--no-debug"}, "dev"},
		{"followed by double dash", []string{"-e", "--", "prod"}, "dev"},
		{"similar long name is not a match", []string{"--environment=prod"}, "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParameterOption(tt.args, names, "dev"); got != tt.want {
				t.Errorf("ParameterOption(%q) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
	if got := ParameterOption([]string{"--env=prod"}, nil, "x"); got != "x" {
		t.Errorf("no names = %q, want default", got)
	}
	if got := ParameterOption([]string{"anything"}, []string{""}, "x"); got != "x" {
		t.Errorf("empty name must never match, got %q", got)
	}
}

func TestHasParameterOption(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		names []string
		want  bool
	}{
		{"absent", []string{"cache:clear"}, []string{"--no-debug"}, false},
		{"nil args", nil, []string{"--no-debug"}, false},
		{"no names", []string{"--no-debug"}, nil, false},
		{"empty name", []string{"anything"}, []string{""}, false},
		{"long flag", []string{"cache:clear", "--no-debug"}, []string{"--no-debug"}, true},
		{"long with value", []string{"--env=prod"}, []string{"--env", "-e"}, true},
		{"short flag", []string{"-e", "prod"}, []string{"--env", "-e"}, true},
		{"short glued", []string{"-eprod"}, []string{"--env", "-e"}, true},
		{"second name", []string{"-n"}, []string{"--no-interaction", "-n"}, true},
		{"after double dash", []string{"--", "--no-debug"}, []string{"--no-debug"}, false},
		{"longer option is not a match", []string{"--no-debugging"}, []string{"--no-debug"}, false},
		{"plain argument is not a match", []string{"no-debug"}, []string{"--no-debug"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasParameterOption(tt.args, tt.names...); got != tt.want {
				t.Errorf("HasParameterOption(%q, %q) = %v, want %v", tt.args, tt.names, got, tt.want)
			}
		})
	}
}
