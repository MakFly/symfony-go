package console

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// maxLineLength is the maximum width of the blocks drawn by Style
// (SymfonyStyle::MAX_LINE_LENGTH).
const maxLineLength = 120

// Style provides the Symfony Style Guide helpers: titles, coloured result
// blocks, tables and interactive questions (Symfony: SymfonyStyle).
//
//	io := console.NewStyle(in, out)
//	io.Title("Creating a user")
//	name, err := io.Ask("Name", "admin")
//	...
//	io.Success("User created")
//
// Blank lines between elements are managed automatically, as in Symfony.
// Questions return their default value without reading anything when the
// input is not interactive.
type Style struct {
	in  *Input
	out *Output
}

// NewStyle returns a Style writing to out and reading answers from in. A nil
// in is treated as a non-interactive input.
func NewStyle(in *Input, out *Output) *Style {
	if out == nil {
		out = NewOutput(nil, nil, false)
	}
	return &Style{in: in, out: out}
}

// Input returns the input questions are read from.
func (s *Style) Input() *Input { return s.in }

// Output returns the underlying output.
func (s *Style) Output() *Output { return s.out }

// ErrorStyle returns a Style writing to the error output
// (SymfonyStyle::getErrorStyle()).
func (s *Style) ErrorStyle() *Style { return &Style{in: s.in, out: s.out.ErrorOutput()} }

// Write writes a message without a trailing newline. See [Output.Write].
func (s *Style) Write(message string) { s.out.Write(message) }

// Writeln writes each line followed by a newline. See [Output.Writeln].
func (s *Style) Writeln(lines ...string) { s.out.Writeln(lines...) }

// NewLine writes n empty lines, one by default.
func (s *Style) NewLine(n ...int) {
	count := 1
	if len(n) > 0 {
		count = n[0]
	}
	if count > 0 {
		s.out.WriteRaw(strings.Repeat("\n", count))
	}
}

// Title displays a command title, underlined with "=".
func (s *Style) Title(message string) { s.heading(message, "=") }

// Section displays a section title, underlined with "-".
func (s *Style) Section(message string) { s.heading(message, "-") }

func (s *Style) heading(message, underline string) {
	s.autoPrependBlock()
	width := s.out.Formatter().visibleWidth(message)
	s.out.Writeln(
		"<comment>"+escapeTrailingBackslash(message)+"</>",
		"<comment>"+strings.Repeat(underline, width)+"</>",
	)
	s.NewLine()
}

// Text displays lines of regular text, indented by one space.
func (s *Style) Text(lines ...string) {
	s.autoPrependText()
	for _, line := range lines {
		s.out.Writeln(" " + line)
	}
}

// Comment displays a comment, each line prefixed with " // ". Style tags in
// the messages are interpreted.
func (s *Style) Comment(messages ...string) {
	s.Block(messages, "", "", "<fg=default;bg=default> // </>", false, false)
}

// Listing displays an unordered list.
func (s *Style) Listing(items ...string) {
	s.autoPrependText()
	for _, item := range items {
		s.out.Writeln(" * " + item)
	}
	s.NewLine()
}

// Success displays a green " [OK] " block.
func (s *Style) Success(messages ...string) {
	s.Block(messages, "OK", "fg=black;bg=green", " ", true, true)
}

// Error displays a red " [ERROR] " block.
func (s *Style) Error(messages ...string) {
	s.Block(messages, "ERROR", "fg=white;bg=red", " ", true, true)
}

// Warning displays a yellow " [WARNING] " block.
func (s *Style) Warning(messages ...string) {
	s.Block(messages, "WARNING", "fg=black;bg=yellow", " ", true, true)
}

// Note displays a " ! [NOTE] " block.
func (s *Style) Note(messages ...string) {
	s.Block(messages, "NOTE", "fg=yellow", " ! ", false, true)
}

// Info displays a green " [INFO] " block.
func (s *Style) Info(messages ...string) {
	s.Block(messages, "INFO", "fg=green", " ", true, true)
}

// Caution displays a red " ! [CAUTION] " block.
func (s *Style) Caution(messages ...string) {
	s.Block(messages, "CAUTION", "fg=white;bg=red", " ! ", true, true)
}

// Block displays messages as a block (SymfonyStyle::block()). blockType is
// the label shown between brackets ("" for none), style an inline style such
// as "fg=black;bg=green" ("" for none), prefix the text put before each line.
// padding surrounds the block with empty lines when the output is decorated,
// and escape protects the messages from tag interpretation.
func (s *Style) Block(messages []string, blockType, style, prefix string, padding, escape bool) {
	s.autoPrependBlock()
	s.writeLines(s.createBlock(messages, blockType, style, prefix, padding, escape))
	s.NewLine()
}

// writeLines writes lines, and nothing at all when there are none (Writeln
// without argument writes an empty line).
func (s *Style) writeLines(lines []string) {
	if len(lines) > 0 {
		s.out.Writeln(lines...)
	}
}

func (s *Style) createBlock(messages []string, blockType, style, prefix string, padding, escape bool) []string {
	formatter := s.out.Formatter()
	lineLength := s.lineLength()
	prefixWidth := formatter.visibleWidth(prefix)
	label := ""
	if blockType != "" {
		label = "[" + blockType + "] "
	}
	indent := strings.Repeat(" ", Width(label))

	var lines []string
	for i, message := range messages {
		// Escaped text has no tags: it is measured, and long words cut, as
		// plain text. Tagged text is never cut, which could split a tag.
		measure := formatter.visibleWidth
		if escape {
			measure = Width
		}
		for _, line := range wrapText(message, lineLength-prefixWidth-Width(label), measure, escape) {
			if escape {
				line = Escape(line)
			}
			lines = append(lines, line)
		}
		if len(messages) > 1 && i < len(messages)-1 {
			lines = append(lines, "")
		}
	}

	first := 0
	if padding && s.out.IsDecorated() {
		first = 1
		lines = append(append([]string{""}, lines...), "")
	}
	for i, line := range lines {
		if label != "" {
			if i == first {
				line = label + line
			} else {
				line = indent + line
			}
		}
		line = prefix + line
		if pad := lineLength - formatter.visibleWidth(line); pad > 0 {
			line += strings.Repeat(" ", pad)
		}
		if style != "" {
			line = "<" + style + ">" + line + "</>"
		}
		lines[i] = line
	}
	return lines
}

// Table displays a table in the Symfony Style Guide layout. Cells may contain
// style tags and line breaks; column widths are computed on the visible text.
func (s *Style) Table(headers []string, rows [][]string) {
	s.writeLines(renderTable(s.out.Formatter(), headers, rows, false))
	s.NewLine()
}

// HorizontalTable displays a table whose headers are the first column
// (SymfonyStyle::horizontalTable()).
func (s *Style) HorizontalTable(headers []string, rows [][]string) {
	s.writeLines(renderTable(s.out.Formatter(), headers, rows, true))
	s.NewLine()
}

// DefinitionList displays key/value pairs, one per line
// (SymfonyStyle::definitionList()).
func (s *Style) DefinitionList(pairs ...[2]string) {
	headers := make([]string, len(pairs))
	row := make([]string, len(pairs))
	for i, pair := range pairs {
		headers[i], row[i] = pair[0], pair[1]
	}
	s.HorizontalTable(headers, [][]string{row})
}

// Ask asks a question and returns the trimmed answer, or defaultValue when
// the answer is empty or the input is not interactive. It returns
// [ErrMissingInput] when the input stream ends before an answer is read.
func (s *Style) Ask(question, defaultValue string) (string, error) {
	return s.AskValidated(question, defaultValue, nil)
}

// AskValidated is Ask with a validator, like the third argument of
// SymfonyStyle::ask(). While the validator returns an error, the error is
// displayed and the question asked again. With a non-interactive input the
// default is validated once, unless it is empty.
func (s *Style) AskValidated(question, defaultValue string, validate func(answer string) error) (string, error) {
	header := " <info>" + escapeTrailingBackslash(question) + "</info>:"
	if defaultValue != "" {
		header = " <info>" + escapeTrailingBackslash(question) + "</info> [<comment>" + Escape(defaultValue) + "</comment>]:"
	}
	return s.ask([]string{header}, defaultValue, false, func(answer string) (string, error) {
		if validate == nil {
			return answer, nil
		}
		return answer, validate(answer)
	})
}

// AskHidden asks a question whose answer is not echoed, e.g. a password
// (SymfonyStyle::askHidden()). It returns "" when the input is not
// interactive. Echo is disabled with the stty program when answers come from
// a terminal; an error is returned if that fails, rather than silently
// showing the answer.
func (s *Style) AskHidden(question string) (string, error) {
	header := " <info>" + escapeTrailingBackslash(question) + "</info>:"
	return s.ask([]string{header}, "", true, func(answer string) (string, error) { return answer, nil })
}

// Confirm asks a yes/no question. Any answer starting with "y" or "Y" is a
// yes, any other non-empty answer is a no.
func (s *Style) Confirm(question string, defaultValue bool) (bool, error) {
	label := "no"
	if defaultValue {
		label = "yes"
	}
	header := " <info>" + escapeTrailingBackslash(question) + " (yes/no)</info> [<comment>" + label + "</comment>]:"
	answer, err := s.ask([]string{header}, "", false, func(answer string) (string, error) { return answer, nil })
	if err != nil {
		return false, err
	}
	if answer == "" {
		return defaultValue, nil
	}
	return answer[0] == 'y' || answer[0] == 'Y', nil
}

// Choice asks the user to pick one of choices, by value or by its number, and
// returns the chosen value. defaultValue ("" for none) is returned for an
// empty answer or a non-interactive input; it must be one of the choices.
func (s *Style) Choice(question string, choices []string, defaultValue string) (string, error) {
	header := " <info>" + escapeTrailingBackslash(question) + "</info>:"
	if defaultValue != "" {
		header = " <info>" + escapeTrailingBackslash(question) + "</info> [<comment>" + Escape(defaultValue) + "</comment>]:"
	}
	lines := []string{header}
	keyWidth := len(strconv.Itoa(max(len(choices)-1, 0)))
	for i, choice := range choices {
		key := strconv.Itoa(i)
		lines = append(lines, "  [<comment>"+key+strings.Repeat(" ", keyWidth-len(key))+"</comment>] "+Escape(choice))
	}
	return s.ask(lines, defaultValue, false, func(answer string) (string, error) {
		for _, choice := range choices {
			if choice == answer {
				return choice, nil
			}
		}
		if i, err := strconv.Atoi(answer); err == nil && i >= 0 && i < len(choices) {
			return choices[i], nil
		}
		return "", fmt.Errorf("Value \"%s\" is invalid", answer)
	})
}

// ask runs the question loop shared by every question type.
func (s *Style) ask(header []string, defaultValue string, hidden bool, validate func(string) (string, error)) (string, error) {
	if s.in == nil || !s.in.IsInteractive() {
		if defaultValue == "" {
			return "", nil
		}
		return validate(defaultValue)
	}
	s.autoPrependBlock()
	for {
		s.out.Writeln(header...)
		s.out.Write(" > ")
		line, err := s.readAnswer(hidden)
		if err != nil {
			return "", err
		}
		// The user's Enter moved the cursor to a new line.
		s.out.noteNewline()
		answer := strings.TrimSpace(line)
		if answer == "" {
			answer = defaultValue
		}
		value, err := validate(answer)
		if err == nil {
			s.NewLine()
			return value, nil
		}
		s.Error(err.Error())
	}
}

func (s *Style) readAnswer(hidden bool) (string, error) {
	if !hidden {
		return s.in.readLine()
	}
	file, ok := s.in.Stream().(*os.File)
	if !ok {
		// Nothing echoes a pipe or an in-memory reader.
		return s.in.readLine()
	}
	if isTerminal, _ := terminalInfo(file); !isTerminal {
		return s.in.readLine()
	}
	restore, err := disableEcho(file)
	if err != nil {
		return "", fmt.Errorf("console: unable to hide the response: %w", err)
	}
	line, readErr := s.in.readLine()
	restoreErr := restore()
	// Enter was not echoed either.
	s.out.WriteRaw("\n")
	return line, errors.Join(readErr, restoreErr)
}

// disableEcho turns terminal echo off with stty, as Symfony's QuestionHelper
// does, and returns a function restoring the previous mode.
func disableEcho(terminal *os.File) (restore func() error, err error) {
	stty := func(args ...string) ([]byte, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = terminal
		return cmd.Output()
	}
	saved, err := stty("-g")
	if err != nil {
		return nil, err
	}
	if _, err := stty("-echo"); err != nil {
		return nil, err
	}
	return func() error {
		_, err := stty(strings.TrimSpace(string(saved)))
		return err
	}, nil
}

func (s *Style) lineLength() int {
	return min(s.out.Width(), maxLineLength)
}

// autoPrependBlock makes sure a block is separated from what precedes it by
// exactly one empty line.
func (s *Style) autoPrependBlock() {
	chars := s.out.lastChars()
	if chars == "" {
		s.NewLine() // nothing written yet: start with an empty line
		return
	}
	s.NewLine(2 - strings.Count(chars, "\n"))
}

// autoPrependText makes sure text starts on its own line.
func (s *Style) autoPrependText() {
	if chars := s.out.lastChars(); chars != "" && !strings.HasSuffix(chars, "\n") {
		s.NewLine()
	}
}

// renderTable lays a table out in the "symfony-style-guide" table style:
// rows of dashes above and below the headers and after the last row, cells
// padded with one space, columns separated by one space, and every line
// starting and ending with a space.
func renderTable(f *Formatter, headers []string, rows [][]string, horizontal bool) []string {
	type tableRow struct {
		cells  []string
		header []bool // per cell: render with the header style
	}
	var grid []tableRow
	headerRows := 0
	if horizontal {
		for i, header := range headers {
			row := tableRow{cells: []string{header}, header: []bool{true}}
			for _, r := range rows {
				cell := ""
				if i < len(r) {
					cell = r[i]
				}
				row.cells = append(row.cells, cell)
				row.header = append(row.header, false)
			}
			grid = append(grid, row)
		}
	} else {
		if len(headers) > 0 {
			grid = append(grid, tableRow{cells: headers, header: allTrue(len(headers))})
			headerRows = 1
		}
		for _, r := range rows {
			grid = append(grid, tableRow{cells: r, header: make([]bool, len(r))})
		}
	}

	columns := 0
	for _, row := range grid {
		columns = max(columns, len(row.cells))
	}
	if columns == 0 {
		return nil
	}
	widths := make([]int, columns)
	for _, row := range grid {
		for i, cell := range row.cells {
			for _, line := range strings.Split(cell, "\n") {
				widths[i] = max(widths[i], f.visibleWidth(line))
			}
		}
	}

	var separator strings.Builder
	separator.WriteByte(' ')
	for _, width := range widths {
		separator.WriteString(strings.Repeat("-", width+2))
		separator.WriteByte(' ')
	}

	lines := []string{separator.String()}
	for n, row := range grid {
		height := 1
		split := make([][]string, columns)
		for i := range split {
			if i < len(row.cells) {
				split[i] = strings.Split(row.cells[i], "\n")
				height = max(height, len(split[i]))
			}
		}
		for l := 0; l < height; l++ {
			var b strings.Builder
			b.WriteByte(' ')
			for i, width := range widths {
				cell := ""
				if l < len(split[i]) {
					cell = split[i][l]
				}
				pad := strings.Repeat(" ", width-f.visibleWidth(cell))
				if i < len(row.header) && row.header[i] {
					cell = "<info>" + escapeTrailingBackslash(cell) + "</info>"
				}
				b.WriteString(" " + cell + pad + " ")
				b.WriteByte(' ')
			}
			lines = append(lines, b.String())
		}
		if n+1 == headerRows && n+1 < len(grid) {
			lines = append(lines, separator.String())
		}
	}
	return append(lines, separator.String())
}

func allTrue(n int) []bool {
	flags := make([]bool, n)
	for i := range flags {
		flags[i] = true
	}
	return flags
}
