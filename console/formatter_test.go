package console

import (
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestFormatterFormat(t *testing.T) {
	const esc = "\x1b"
	tests := []struct {
		name      string
		in        string
		decorated string
		plain     string
	}{
		{"no tags", "plain text", "plain text", "plain text"},
		{"empty", "", "", ""},
		{"info", "<info>ok</info>", esc + "[32mok" + esc + "[39m", "ok"},
		{"comment", "<comment>ok</comment>", esc + "[33mok" + esc + "[39m", "ok"},
		{"error", "<error>ko</error>", esc + "[37;41mko" + esc + "[39;49m", "ko"},
		{"question", "<question>why</question>", esc + "[30;46mwhy" + esc + "[39;49m", "why"},
		{"short closing tag", "<info>ok</> done", esc + "[32mok" + esc + "[39m done", "ok done"},
		{"text around", "a <info>b</info> c", "a " + esc + "[32mb" + esc + "[39m c", "a b c"},
		{"uppercase tag", "<INFO>ok</INFO>", esc + "[32mok" + esc + "[39m", "ok"},
		{"inline fg", "<fg=red>x</>", esc + "[31mx" + esc + "[39m", "x"},
		{"inline fg and bg", "<fg=red;bg=blue>x</>", esc + "[31;44mx" + esc + "[39;49m", "x"},
		{
			"inline with options", "<fg=red;bg=blue;options=bold,underscore>x</>",
			esc + "[31;44;1;4mx" + esc + "[39;49;22;24m", "x",
		},
		{"options only", "<options=bold>x</>", esc + "[1mx" + esc + "[22m", "x"},
		{"bright colour", "<fg=bright-red;bg=gray>x</>", esc + "[91;100mx" + esc + "[39;49m", "x"},
		{"hex colour", "<fg=#ff8800>x</>", esc + "[38;2;255;136;0mx" + esc + "[39m", "x"},
		{"short hex background", "<bg=#f80>x</>", esc + "[48;2;255;136;0mx" + esc + "[49m", "x"},
		{
			"href", "<href=https://symfony.com>Symfony</>",
			esc + "]8;;https://symfony.com" + esc + "\\Symfony" + esc + "]8;;" + esc + "\\", "Symfony",
		},
		{
			"nested", "<error>a <info>b</info> c</error>",
			esc + "[37;41ma " + esc + "[39;49m" + esc + "[32mb" + esc + "[39m" + esc + "[37;41m c" + esc + "[39;49m", "a b c",
		},
		{
			"multiline is styled line by line", "<info>a\n\nb</info>",
			esc + "[32ma" + esc + "[39m\n\n" + esc + "[32mb" + esc + "[39m", "a\n\nb",
		},
		{"escaped tag", `\<info>not styled\</info>`, "<info>not styled</info>", "<info>not styled</info>"},
		{"escaped opening only", `\<info>x</info>`, "<info>x", "<info>x"},
		{"unknown tag is kept", "<foo>x</foo>", "<foo>x</foo>", "<foo>x</foo>"},
		{"unknown colour is kept", "<fg=nope>x</>", "<fg=nope>x", "<fg=nope>x"},
		{"unknown option is kept", "<options=sparkle>x</>", "<options=sparkle>x", "<options=sparkle>x"},
		{"unknown inline key is kept", "<size=3>x</>", "<size=3>x", "<size=3>x"},
		{"not a tag", "a < b and c > d", "a < b and c > d", "a < b and c > d"},
		{"comparison", "if a<b then", "if a<b then", "if a<b then"},
		{"email address", "John <john@example.com>", "John <john@example.com>", "John <john@example.com>"},
		{"digits are not tags", "<3> <123>", "<3> <123>", "<3> <123>"},
		{"empty brackets", "<> x", "<> x", "<> x"},
		{"unclosed tag", "<info>open", esc + "[32mopen" + esc + "[39m", "open"},
		{"stray closing tag", "x</info>y</>z", "xyz", "xyz"},
		{"mismatched closing tag", "<info>a</comment>b</info>c", esc + "[32ma" + esc + "[39m" + esc + "[32mb" + esc + "[39mc", "abc"},
		{"escaped greater-than", `a \> b`, "a > b", "a > b"},
		{"unicode", "<info>héllo wörld ✓</info>", esc + "[32mhéllo wörld ✓" + esc + "[39m", "héllo wörld ✓"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewFormatter(true).Format(tt.in); got != tt.decorated {
				t.Errorf("decorated Format(%q)\n got %q\nwant %q", tt.in, got, tt.decorated)
			}
			if got := NewFormatter(false).Format(tt.in); got != tt.plain {
				t.Errorf("plain Format(%q)\n got %q\nwant %q", tt.in, got, tt.plain)
			}
		})
	}
}

func TestFormatterCallsAreIndependent(t *testing.T) {
	f := NewFormatter(true)
	f.Format("<error>left open")
	if got := f.Format("next"); got != "next" {
		t.Errorf("an unclosed tag leaked into the next call: %q", got)
	}
}

func TestFormatterCustomStyles(t *testing.T) {
	f := NewFormatter(true)
	if f.HasStyle("fire") || !f.HasStyle("info") || !f.HasStyle("INFO") {
		t.Error("unexpected default styles")
	}
	if err := f.SetStyle("Fire", FormatterStyle{Foreground: "red", Background: "yellow", Options: []string{"bold", "blink"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := f.Format("<fire>hot</fire>"), "\x1b[31;43;1;5mhot\x1b[39;49;22;25m"; got != want {
		t.Errorf("custom style\n got %q\nwant %q", got, want)
	}
	if got := f.RemoveDecoration("<fire>hot</fire>"); got != "hot" {
		t.Errorf("RemoveDecoration with a custom style = %q", got)
	}
	// The package-level helper only knows the default styles.
	if got := RemoveDecoration("<fire>hot</fire>"); got != "<fire>hot</fire>" {
		t.Errorf("RemoveDecoration = %q", got)
	}

	f.SetDecorated(false)
	if f.IsDecorated() || f.Format("<fire>hot</fire>") != "hot" {
		t.Error("SetDecorated(false) must strip tags")
	}

	invalid := []FormatterStyle{
		{Foreground: "nope"},
		{Background: "nope"},
		{Foreground: "#12"},
		{Foreground: "#gggggg"},
		{Options: []string{"sparkle"}},
	}
	for _, style := range invalid {
		if err := f.SetStyle("bad", style); err == nil {
			t.Errorf("SetStyle(%+v) succeeded, want an error", style)
		}
	}
	if f.HasStyle("bad") {
		t.Error("an invalid style must not be registered")
	}
}

func TestEscape(t *testing.T) {
	tests := []struct {
		in      string
		escaped string
	}{
		{"", ""},
		{"plain", "plain"},
		{"<info>x</info>", `\<info\>x\</info\>`},
		{"a < b > c", `a \< b \> c`},
		{"<<", `\<\<`},
		{`already \<escaped`, `already \<escaped`},
		{"généré <é>", `généré \<é\>`},
		{`C:\dir\`, "C:\\dir\x00"},
		{`two\\`, "two\x00\x00"},
		{`mid\dle`, `mid\dle`},
	}
	for _, tt := range tests {
		if got := Escape(tt.in); got != tt.escaped {
			t.Errorf("Escape(%q) = %q, want %q", tt.in, got, tt.escaped)
		}
	}
}

func TestEscapeRoundTrip(t *testing.T) {
	inputs := []string{
		"<info>x</info>", "a < b > c", "<<>>", "</>", `C:\dir\`, `trailing\\`, "<fg=red>", "plain", "",
		"<error>multi\nline</error>", "héllo <wörld>", "<href=https://x.y>z</>",
	}
	for _, decorated := range []bool{true, false} {
		f := NewFormatter(decorated)
		for _, in := range inputs {
			if got := f.Format(Escape(in)); got != in {
				t.Errorf("decorated=%v: Format(Escape(%q)) = %q", decorated, in, got)
			}
			// Escaped text must stay literal when wrapped in a style.
			wrapped := f.Format("<info>" + Escape(in) + "</info>")
			if got := ansiPattern.ReplaceAllString(wrapped, ""); got != in {
				t.Errorf("decorated=%v: wrapped escape of %q rendered %q", decorated, in, got)
			}
		}
	}
}

func TestRemoveDecoration(t *testing.T) {
	tests := []struct{ in, want string }{
		{"<info>a</info> <comment>b</>", "a b"},
		{"\x1b[32mgreen\x1b[39m", "green"},
		{"\x1b]8;;https://x.y\x1b\\link\x1b]8;;\x1b\\", "link"},
		{`\<info>`, "<info>"},
		{"<fg=red;options=bold>x</>", "x"},
		{"plain", "plain"},
	}
	for _, tt := range tests {
		if got := RemoveDecoration(tt.in); got != tt.want {
			t.Errorf("RemoveDecoration(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestWidth(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"abc", 3},
		{"héllo", 5},
		{"e\u0301", 1},   // e + combining acute accent
		{"日本語", 6},       // wide characters
		{"ｆｕｌｌ", 8},      // fullwidth forms
		{"한글", 4},        // Hangul
		{"🚀", 2},         // emoji
		{"a\u200bb", 2},  // zero-width space
		{"tab\there", 7}, // control characters have no width
		{"Ünïcödé ✓", 9},
	}
	for _, tt := range tests {
		if got := Width(tt.in); got != tt.want {
			t.Errorf("Width(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestWrapText(t *testing.T) {
	visible := NewFormatter(false).visibleWidth
	tests := []struct {
		name    string
		text    string
		width   int
		measure func(string) int
		cut     bool
		want    []string
	}{
		{"fits", "short", 10, Width, true, []string{"short"}},
		{"empty", "", 10, Width, true, []string{""}},
		{"exact fit", "1234567890", 10, Width, true, []string{"1234567890"}},
		{"wraps on spaces", "aaa bbb ccc ddd", 7, Width, true, []string{"aaa bbb", "ccc ddd"}},
		{"keeps line breaks", "aaa\nbbb ccc", 3, Width, true, []string{"aaa", "bbb", "ccc"}},
		{"windows line breaks", "aaa\r\nbbb", 5, Width, true, []string{"aaa", "bbb"}},
		{"cuts long words", "abcdefghij", 4, Width, true, []string{"abcd", "efgh", "ij"}},
		{"long word after short", "ab cdefghij", 4, Width, true, []string{"ab", "cdef", "ghij"}},
		{"does not cut when asked not to", "abcdefghij", 4, Width, false, []string{"abcdefghij"}},
		{"multibyte cut", "ééééé", 2, Width, true, []string{"éé", "éé", "é"}},
		{"wide characters", "日本語日本語", 4, Width, true, []string{"日本", "語日", "本語"}},
		{"tags have no width", "<info>aaa</info> <info>bbb</info> ccc", 7, visible, false, []string{"<info>aaa</info> <info>bbb</info>", "ccc"}},
		{"zero width is clamped", "ab", 0, Width, true, []string{"a", "b"}},
		{"negative width is clamped", "ab", -5, Width, true, []string{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := wrapText(tt.text, tt.width, tt.measure, tt.cut); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("wrapText(%q, %d) = %q, want %q", tt.text, tt.width, got, tt.want)
			}
		})
	}
}

func TestFormatterConcurrentUse(t *testing.T) {
	f := NewFormatter(true)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if i%2 == 0 {
					_ = f.SetStyle("custom", FormatterStyle{Foreground: "red"})
					f.SetDecorated(j%2 == 0)
				}
				if got := RemoveDecoration(f.Format("<info>a</info> <custom>b</custom>")); !strings.HasPrefix(got, "a ") {
					t.Errorf("unexpected output %q", got)
				}
			}
		}(i)
	}
	wg.Wait()
}
