package console

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// FormatterStyle describes how a piece of text is rendered: colours, text
// options and an optional hyperlink (Symfony: OutputFormatterStyle).
//
// Colours are "black", "red", "green", "yellow", "blue", "magenta", "cyan",
// "white", "default", "gray", the "bright-" variants ("bright-red", ...) or a
// hexadecimal value such as "#ff8800". Options are "bold", "underscore",
// "blink", "reverse" and "conceal".
type FormatterStyle struct {
	Foreground string
	Background string
	Options    []string
	Href       string
}

var (
	baseColors = map[string]int{
		"black": 0, "red": 1, "green": 2, "yellow": 3, "blue": 4,
		"magenta": 5, "cyan": 6, "white": 7, "default": 9,
	}
	brightColors = map[string]int{
		"gray": 0, "bright-red": 1, "bright-green": 2, "bright-yellow": 3, "bright-blue": 4,
		"bright-magenta": 5, "bright-cyan": 6, "bright-white": 7,
	}
	textOptions = map[string][2]string{
		"bold":       {"1", "22"},
		"underscore": {"4", "24"},
		"blink":      {"5", "25"},
		"reverse":    {"7", "27"},
		"conceal":    {"8", "28"},
	}
)

// ansiStyle is a compiled FormatterStyle.
type ansiStyle struct {
	set   string // "37;41"
	unset string // "39;49"
	href  string
}

func (s ansiStyle) apply(text string) string {
	if s.href != "" {
		text = "\x1b]8;;" + s.href + "\x1b\\" + text + "\x1b]8;;\x1b\\"
	}
	if s.set == "" {
		return text
	}
	return "\x1b[" + s.set + "m" + text + "\x1b[" + s.unset + "m"
}

func (s FormatterStyle) compile() (ansiStyle, error) {
	var set, unset []string
	if s.Foreground != "" {
		code, err := colorCode(s.Foreground, false)
		if err != nil {
			return ansiStyle{}, err
		}
		set, unset = append(set, code), append(unset, "39")
	}
	if s.Background != "" {
		code, err := colorCode(s.Background, true)
		if err != nil {
			return ansiStyle{}, err
		}
		set, unset = append(set, code), append(unset, "49")
	}
	for _, option := range s.Options {
		codes, ok := textOptions[strings.ToLower(strings.TrimSpace(option))]
		if !ok {
			return ansiStyle{}, fmt.Errorf("console: invalid option specified: %q", option)
		}
		set, unset = append(set, codes[0]), append(unset, codes[1])
	}
	return ansiStyle{set: strings.Join(set, ";"), unset: strings.Join(unset, ";"), href: s.Href}, nil
}

func colorCode(color string, background bool) (string, error) {
	color = strings.ToLower(strings.TrimSpace(color))
	if strings.HasPrefix(color, "#") {
		hex := color[1:]
		if len(hex) == 3 {
			hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
		}
		n, err := strconv.ParseUint(hex, 16, 32)
		if err != nil || len(hex) != 6 {
			return "", fmt.Errorf("console: invalid %q color", color)
		}
		prefix := "38"
		if background {
			prefix = "48"
		}
		return fmt.Sprintf("%s;2;%d;%d;%d", prefix, n>>16&0xff, n>>8&0xff, n&0xff), nil
	}
	if n, ok := baseColors[color]; ok {
		if background {
			return strconv.Itoa(40 + n), nil
		}
		return strconv.Itoa(30 + n), nil
	}
	if n, ok := brightColors[color]; ok {
		if background {
			return strconv.Itoa(100 + n), nil
		}
		return strconv.Itoa(90 + n), nil
	}
	return "", fmt.Errorf("console: invalid %q color", color)
}

// Formatter turns Symfony style tags into ANSI escape sequences, or strips
// them when it is not decorated (Symfony: OutputFormatter).
//
// Supported tags: the named styles <info>, <comment>, <error> and <question>
// (plus those registered with SetStyle), inline styles such as
// <fg=red;bg=blue;options=bold,underscore>, hyperlinks with <href=URL>, and
// the closing forms </info> and </>. A tag preceded by a backslash is printed
// literally; unknown tags are left untouched.
//
// Unlike Symfony's formatter, each Format call is independent: a tag left
// open does not leak into the next call. A Formatter is safe for concurrent
// use.
type Formatter struct {
	mu        sync.RWMutex
	decorated bool
	styles    map[string]ansiStyle
}

// NewFormatter returns a formatter with Symfony's default styles: info
// (green), comment (yellow), error (white on red) and question (black on
// cyan).
func NewFormatter(decorated bool) *Formatter {
	f := &Formatter{decorated: decorated, styles: make(map[string]ansiStyle)}
	for name, style := range map[string]FormatterStyle{
		"error":    {Foreground: "white", Background: "red"},
		"info":     {Foreground: "green"},
		"comment":  {Foreground: "yellow"},
		"question": {Foreground: "black", Background: "cyan"},
	} {
		// The built-in styles are valid by construction.
		f.styles[name], _ = style.compile()
	}
	return f
}

// SetStyle registers or replaces a named style usable as <name>...</name>
// (Symfony: OutputFormatter::setStyle()). It returns an error when the style
// uses an unknown colour or option.
func (f *Formatter) SetStyle(name string, style FormatterStyle) error {
	compiled, err := style.compile()
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.styles[strings.ToLower(name)] = compiled
	return nil
}

// HasStyle reports whether a named style is registered.
func (f *Formatter) HasStyle(name string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	_, ok := f.styles[strings.ToLower(name)]
	return ok
}

// IsDecorated reports whether tags are rendered as ANSI escape sequences.
func (f *Formatter) IsDecorated() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.decorated
}

// SetDecorated enables or disables ANSI rendering.
func (f *Formatter) SetDecorated(decorated bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decorated = decorated
}

// tagPattern is Symfony's OutputFormatter tag expression.
var tagPattern = regexp.MustCompile(`(?i)<(([a-z](?:[^\\<>]|\\.)*)|/([a-z][^<>]*)?)>`)

// inlineStylePattern splits "fg=red;bg=blue" into its key/value pairs.
var inlineStylePattern = regexp.MustCompile(`([^=]+)=([^;]+)(;|$)`)

var unescaper = strings.NewReplacer("\x00", `\`, `\<`, "<", `\>`, ">")

// Format renders the style tags of message (Symfony:
// OutputFormatter::format()).
func (f *Formatter) Format(message string) string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.format(message, f.decorated)
}

// render formats message with an explicit decoration, for outputs whose
// streams are decorated independently.
func (f *Formatter) render(message string, decorated bool) string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.format(message, decorated)
}

// format must be called with f.mu held.
func (f *Formatter) format(message string, decorated bool) string {
	if !strings.ContainsAny(message, "<>\x00") {
		return message
	}
	var (
		b      strings.Builder
		stack  []ansiStyle
		offset int
	)
	emit := func(text string) {
		if text == "" {
			return
		}
		// Unescaped chunk by chunk, before styling: unescaping the whole
		// output would also eat the backslash of a hyperlink terminator
		// (ESC + "\") followed by a literal "<" or ">".
		text = unescaper.Replace(text)
		if !decorated || len(stack) == 0 {
			b.WriteString(text)
			return
		}
		current := stack[len(stack)-1]
		for i, line := range strings.Split(text, "\n") {
			if i > 0 {
				b.WriteByte('\n')
			}
			if line != "" {
				b.WriteString(current.apply(line))
			}
		}
	}
	for _, m := range tagPattern.FindAllStringSubmatchIndex(message, -1) {
		pos, end := m[0], m[1]
		if pos != 0 && message[pos-1] == '\\' {
			continue // escaped tag: left for the final unescaping
		}
		emit(message[offset:pos])
		offset = end

		text := message[pos:end]
		if text == "</>" {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		open := text[1] != '/'
		var tag string
		if open {
			tag = message[m[2]:m[3]]
		} else {
			tag = message[m[6]:m[7]]
		}
		style, ok := f.styleFromTag(tag)
		switch {
		case !ok:
			emit(text) // not a style: print the tag as is
		case open:
			stack = append(stack, style)
		default:
			// Close the innermost matching style and everything above it.
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i] == style {
					stack = stack[:i]
					break
				}
			}
		}
	}
	emit(message[offset:])
	return b.String()
}

// styleFromTag resolves a tag body ("info", "fg=red;options=bold") to a style.
func (f *Formatter) styleFromTag(tag string) (ansiStyle, bool) {
	if style, ok := f.styles[strings.ToLower(tag)]; ok {
		return style, true
	}
	matches := inlineStylePattern.FindAllStringSubmatch(tag, -1)
	if len(matches) == 0 {
		return ansiStyle{}, false
	}
	var style FormatterStyle
	for _, m := range matches {
		switch strings.ToLower(m[1]) {
		case "fg":
			style.Foreground = m[2]
		case "bg":
			style.Background = m[2]
		case "href":
			style.Href = strings.NewReplacer(`\<`, "<", `\>`, ">").Replace(m[2])
		case "options":
			style.Options = append(style.Options, strings.FieldsFunc(m[2], func(r rune) bool { return r == ',' || r == ';' })...)
		default:
			return ansiStyle{}, false
		}
	}
	compiled, err := style.compile()
	if err != nil {
		// Symfony throws on an unknown colour; printing the tag literally is
		// the safe equivalent while writing output.
		return ansiStyle{}, false
	}
	return compiled, true
}

// Escape escapes the "<" and ">" characters of s so that it is printed
// literally instead of being interpreted as style tags. Use it on any text
// that does not come from the developer (Symfony: OutputFormatter::escape()).
func Escape(s string) string {
	if !strings.ContainsAny(s, `<>\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c == '<' || c == '>') && (i == 0 || s[i-1] != '\\') {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return escapeTrailingBackslash(b.String())
}

// escapeTrailingBackslash protects trailing backslashes so that they do not
// escape a tag appended right after the text
// (OutputFormatter::escapeTrailingBackslash()).
func escapeTrailingBackslash(s string) string {
	if !strings.HasSuffix(s, `\`) {
		return s
	}
	trimmed := strings.TrimRight(s, `\`)
	n := len(s) - len(trimmed)
	return strings.ReplaceAll(trimmed, "\x00", "") + strings.Repeat("\x00", n)
}

var (
	ansiPattern = regexp.MustCompile("\x1b\\[[0-9;]*m")
	linkPattern = regexp.MustCompile("\x1b\\]8;[^;]*;[^\x1b]*\x1b\\\\")
)

// RemoveDecoration returns the visible text of s: the style tags known to the
// formatter and ANSI escape sequences are removed, and escaped characters are
// unescaped (Symfony: Helper::removeDecoration()).
func (f *Formatter) RemoveDecoration(s string) string {
	f.mu.RLock()
	s = f.format(s, false)
	f.mu.RUnlock()
	if strings.Contains(s, "\x1b") {
		s = linkPattern.ReplaceAllString(ansiPattern.ReplaceAllString(s, ""), "")
	}
	return s
}

// RemoveDecoration returns the visible text of s using the default styles.
// See [Formatter.RemoveDecoration].
func RemoveDecoration(s string) string { return NewFormatter(false).RemoveDecoration(s) }

// Width returns the number of terminal columns needed to display the plain
// string s: it counts characters, not bytes, treats combining marks as
// zero-width and East Asian wide characters and emoji as two columns
// (Symfony: Helper::width()). Call [RemoveDecoration] first on text that
// contains style tags.
func Width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

func runeWidth(r rune) int {
	switch {
	case r < 0x20 || (r >= 0x7f && r < 0xa0):
		return 0
	case r < 0x300:
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case r >= 0x1100 && r <= 0x115f, // Hangul Jamo
		r >= 0x2e80 && r <= 0xa4cf && r != 0x303f, // CJK
		r >= 0xac00 && r <= 0xd7a3,                // Hangul syllables
		r >= 0xf900 && r <= 0xfaff,                // CJK compatibility ideographs
		r >= 0xfe30 && r <= 0xfe6f,                // CJK compatibility forms
		r >= 0xff00 && r <= 0xff60,                // fullwidth forms
		r >= 0xffe0 && r <= 0xffe6,
		r >= 0x1f300 && r <= 0x1f6ff, // emoji
		r >= 0x1f900 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x3fffd,
		unicode.Is(wideSymbols, r):
		return 2
	}
	return 1
}

// wideSymbols lists the East Asian Wide symbols that sit outside the blocks
// handled by runeWidth: the emoji of the technical, miscellaneous and dingbat
// blocks (U+2705, U+274C, U+2B50, ...), the enclosed ideographs and the
// coloured circles and squares.
var wideSymbols = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x231a, 0x231b, 1}, {0x2329, 0x232a, 1}, {0x23e9, 0x23ec, 1}, {0x23f0, 0x23f0, 1}, {0x23f3, 0x23f3, 1},
		{0x25fd, 0x25fe, 1}, {0x2614, 0x2615, 1}, {0x2648, 0x2653, 1}, {0x267f, 0x267f, 1}, {0x2693, 0x2693, 1},
		{0x26a1, 0x26a1, 1}, {0x26aa, 0x26ab, 1}, {0x26bd, 0x26be, 1}, {0x26c4, 0x26c5, 1}, {0x26ce, 0x26ce, 1},
		{0x26d4, 0x26d4, 1}, {0x26ea, 0x26ea, 1}, {0x26f2, 0x26f3, 1}, {0x26f5, 0x26f5, 1}, {0x26fa, 0x26fa, 1},
		{0x26fd, 0x26fd, 1}, {0x2705, 0x2705, 1}, {0x270a, 0x270b, 1}, {0x2728, 0x2728, 1}, {0x274c, 0x274c, 1},
		{0x274e, 0x274e, 1}, {0x2753, 0x2755, 1}, {0x2757, 0x2757, 1}, {0x2795, 0x2797, 1}, {0x27b0, 0x27b0, 1},
		{0x27bf, 0x27bf, 1}, {0x2b1b, 0x2b1c, 1}, {0x2b50, 0x2b50, 1}, {0x2b55, 0x2b55, 1},
	},
	R32: []unicode.Range32{
		{0x1f004, 0x1f004, 1}, {0x1f0cf, 0x1f0cf, 1}, {0x1f18e, 0x1f18e, 1}, {0x1f191, 0x1f19a, 1},
		{0x1f200, 0x1f202, 1}, {0x1f210, 0x1f23b, 1}, {0x1f240, 0x1f248, 1}, {0x1f250, 0x1f251, 1},
		{0x1f7e0, 0x1f7eb, 1}, {0x1f7f0, 0x1f7f0, 1},
	},
}

// visibleWidth is the display width of a string that may contain style tags.
func (f *Formatter) visibleWidth(s string) int { return Width(f.RemoveDecoration(s)) }

// wrapText wraps text on spaces so that no line is wider than width columns,
// as measured by measure. Words wider than a line are cut when cut is true.
func wrapText(text string, width int, measure func(string) int, cut bool) []string {
	if width < 1 {
		width = 1
	}
	var lines []string
	flush := func(line string) {
		for cut && Width(line) > width {
			w, at := 0, 0
			for i, r := range line {
				w += runeWidth(r)
				if w > width && i > 0 {
					at = i
					break
				}
			}
			if at == 0 {
				break
			}
			lines, line = append(lines, line[:at]), line[at:]
		}
		lines = append(lines, line)
	}
	for _, paragraph := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if measure(paragraph) <= width {
			lines = append(lines, paragraph)
			continue
		}
		words := strings.Split(paragraph, " ")
		current := words[0]
		for _, word := range words[1:] {
			if measure(current)+1+measure(word) <= width {
				current += " " + word
				continue
			}
			flush(current)
			current = word
		}
		flush(current)
	}
	return lines
}
