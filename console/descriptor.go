package console

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// helpCommand is the built-in "help" command.
type helpCommand struct{ app *Application }

func (c *helpCommand) Configure(def *Definition) {
	def.SetName("help").
		SetDescription("Display help for a command").
		AddArgument("command_name", ArgOptional, "The command name", "help").
		SetHelp(`The <info>%command.name%</info> command displays help for a given command:

  <info>%command.full_name% list</info>

To display the list of available commands, please use the <info>list</info> command.`)
}

func (c *helpCommand) Execute(_ context.Context, in *Input, out *Output) error {
	reg, err := c.app.find(in.Argument("command_name"))
	if err != nil {
		return err
	}
	return c.app.describeCommand(out, reg.def)
}

// listCommand is the built-in "list" command.
type listCommand struct{ app *Application }

func (c *listCommand) Configure(def *Definition) {
	def.SetName("list").
		SetDescription("List commands").
		AddArgument("namespace", ArgOptional, "The namespace name").
		AddOption("raw", "", ValueNone, "To output raw command list").
		SetHelp(`The <info>%command.name%</info> command lists all commands:

  <info>%command.full_name%</info>

You can also display the commands for a specific namespace:

  <info>%command.full_name% test</info>

It's also possible to get raw list of commands (useful for embedding command runner):

  <info>%command.full_name% --raw</info>`)
}

func (c *listCommand) Execute(_ context.Context, in *Input, out *Output) error {
	return c.app.describeApplication(out, in.Argument("namespace"), in.OptionBool("raw"))
}

// describeApplication writes the output of the list command (Symfony:
// TextDescriptor::describeApplication()).
func (a *Application) describeApplication(out *Output, namespace string, raw bool) error {
	regs := a.sorted(false)
	if namespace != "" {
		resolved, err := a.findNamespace(namespace)
		if err != nil {
			return err
		}
		namespace = resolved
		depth := strings.Count(namespace, ":") + 1
		var filtered []*registration
		for _, reg := range regs {
			if extractNamespace(reg.def.name, depth) == namespace {
				filtered = append(filtered, reg)
			}
		}
		regs = filtered
	}

	width := 0
	for _, reg := range regs {
		width = max(width, Width(reg.def.name))
	}
	width += 2

	if raw {
		formatter := out.Formatter()
		for _, reg := range regs {
			out.WriteRaw(strings.TrimRight(padRight(reg.def.name, width)+" "+formatter.RemoveDecoration(reg.def.description), " ") + "\n")
		}
		return nil
	}

	var b strings.Builder
	b.WriteString(a.LongVersion() + "\n\n")
	b.WriteString("<comment>Usage:</comment>\n")
	b.WriteString("  command [options] [arguments]\n\n")
	describeInput(&b, nil, a.def.options)
	b.WriteString("\n\n")

	if namespace != "" {
		b.WriteString("<comment>Available commands for the \"" + namespace + "\" namespace:</comment>")
	} else {
		b.WriteString("<comment>Available commands:</comment>")
	}

	// Commands are grouped by the first segment of their name; commands
	// without namespace come first.
	groups := make(map[string][]*registration)
	for _, reg := range regs {
		group := extractNamespace(reg.def.name, 1)
		groups[group] = append(groups[group], reg)
	}
	names := make([]string, 0, len(groups))
	for group := range groups {
		names = append(names, group)
	}
	sort.Strings(names)
	for _, group := range names {
		if namespace == "" && group != "" {
			b.WriteString("\n <comment>" + group + "</comment>")
		}
		for _, reg := range groups[group] {
			aliases := ""
			if len(reg.def.aliases) > 0 {
				aliases = "[" + strings.Join(reg.def.aliases, "|") + "] "
			}
			line := "  <info>" + reg.def.name + "</info>" + strings.Repeat(" ", width-Width(reg.def.name)) + aliases + reg.def.description
			b.WriteString("\n" + strings.TrimRight(line, " "))
		}
	}
	b.WriteString("\n")
	out.Write(b.String())
	return nil
}

// describeCommand writes the output of the help command (Symfony:
// TextDescriptor::describeCommand()).
func (a *Application) describeCommand(out *Output, def *Definition) error {
	merged, err := a.mergedDefinition(def, nil)
	if err != nil {
		return err
	}

	var b strings.Builder
	if def.description != "" {
		b.WriteString("<comment>Description:</comment>\n")
		b.WriteString("  " + def.description + "\n\n")
	}
	b.WriteString("<comment>Usage:</comment>")
	for _, usage := range append([]string{def.ShortSynopsis()}, def.aliases...) {
		b.WriteString("\n  " + Escape(usage))
	}
	b.WriteString("\n")

	if len(merged.arguments) > 0 || len(merged.options) > 0 {
		b.WriteString("\n")
		describeInput(&b, merged.arguments, merged.options)
		b.WriteString("\n")
	}

	if help := processHelp(def); help != "" && help != def.description {
		b.WriteString("\n<comment>Help:</comment>\n")
		b.WriteString("  " + strings.ReplaceAll(help, "\n", "\n  ") + "\n")
	}
	out.Write(b.String())
	return nil
}

// processHelp replaces the %command.name% and %command.full_name%
// placeholders (Symfony: Command::getProcessedHelp()).
func processHelp(def *Definition) string {
	binary := "console"
	if len(os.Args) > 0 && os.Args[0] != "" {
		binary = filepath.Base(os.Args[0])
	}
	return strings.NewReplacer(
		"%command.name%", def.name,
		"%command.full_name%", binary+" "+def.name,
	).Replace(def.help)
}

var lineBreakPattern = regexp.MustCompile(`\s*[\r\n]\s*`)

// describeInput writes the "Arguments:" and "Options:" sections (Symfony:
// TextDescriptor::describeInputDefinition()).
func describeInput(b *strings.Builder, arguments []*Argument, options []*Option) {
	total := 0
	for _, opt := range options {
		// "-" + shortcut + ", --" + name
		length := 1 + max(Width(opt.shortcut), 1) + 4 + Width(opt.name)
		switch {
		case opt.IsNegatable():
			length += 6 + Width(opt.name) // |--no- + name
		case opt.AcceptsValue():
			length += 1 + Width(opt.name) // = + value
			if opt.IsValueOptional() {
				length += 2 // [ + ]
			}
		}
		total = max(total, length)
	}
	for _, arg := range arguments {
		total = max(total, Width(arg.name))
	}
	// + 4 = 2 spaces before <info>, 2 spaces after </info>
	continuation := "\n" + strings.Repeat(" ", total+4)

	if len(arguments) > 0 {
		b.WriteString("<comment>Arguments:</comment>\n")
		for _, arg := range arguments {
			defaultText := ""
			if list, isList := arg.def.([]string); arg.def != nil && (!isList || len(list) > 0) {
				defaultText = "<comment> [default: " + Escape(formatDefault(arg.rawDefault)) + "]</comment>"
			}
			line := "  <info>" + arg.name + "</info>  " + strings.Repeat(" ", total-Width(arg.name)) +
				lineBreakPattern.ReplaceAllString(arg.description, continuation) + defaultText
			b.WriteString(strings.TrimRight(line, " ") + "\n")
		}
	}
	if len(arguments) > 0 && len(options) > 0 {
		b.WriteString("\n")
	}
	if len(options) == 0 {
		return
	}

	b.WriteString("<comment>Options:</comment>")
	// Options with several shortcuts (-v|vv|vvv) are listed last.
	ordered := make([]*Option, 0, len(options))
	var later []*Option
	for _, opt := range options {
		if len(opt.shortcut) > 1 {
			later = append(later, opt)
		} else {
			ordered = append(ordered, opt)
		}
	}
	for _, opt := range append(ordered, later...) {
		defaultText := ""
		if list, isList := opt.def.([]string); opt.AcceptsValue() && opt.def != nil && (!isList || len(list) > 0) {
			defaultText = "<comment> [default: " + Escape(formatDefault(opt.rawDefault)) + "]</comment>"
		}
		value := ""
		if opt.AcceptsValue() {
			value = "=" + strings.ToUpper(opt.name)
			if opt.IsValueOptional() {
				value = "[" + value + "]"
			}
		}
		synopsis := "    "
		if opt.shortcut != "" {
			synopsis = "-" + opt.shortcut + ", "
		}
		if opt.IsNegatable() {
			synopsis += "--" + opt.name + "|--no-" + opt.name
		} else {
			synopsis += "--" + opt.name + value
		}
		multiple := ""
		if opt.IsArray() {
			multiple = "<comment> (multiple values allowed)</comment>"
		}
		line := "  <info>" + Escape(synopsis) + "</info>  " + strings.Repeat(" ", max(total-Width(synopsis), 0)) +
			lineBreakPattern.ReplaceAllString(opt.description, continuation) + defaultText + multiple
		b.WriteString("\n" + strings.TrimRight(line, " "))
	}
}
