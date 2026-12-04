package dotenv

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	lookup := func(name string) (string, bool) {
		if name == "HOME_DIR" {
			return "/home/app", true
		}
		return "", false
	}
	content := "\uFEFF# comment\n" +
		"APP_ENV=dev\n" +
		"export APP_SECRET='s3cr$t # not a comment'\n" +
		"EMPTY=\n" +
		"SPACED=value   # trailing comment\n" +
		"QUOTED=\"line1\\nline2 \\\"q\\\" \\$5 $APP_ENV\"\n" +
		"CONCAT=a\"b c\"'d'$APP_ENV\n" +
		"URL=mysql://user:p%40ss@127.0.0.1:3306/db?serverVersion=8&charset=utf8mb4\n" +
		"PATH_REF=${HOME_DIR}/var\n" +
		"DEFAULTED=${MISSING:-fallback}/x\n" +
		"ASSIGNED=${NEW_VAR:=created}\n" +
		"UNSET_REF=[$NOPE]\n" +
		"ESCAPED=a\\ b\\$c\n" +
		"MULTI='first\nsecond'\n" +
		"DOLLAR=cost$\n" +
		"LAST=end"
	vars, err := Parse(content, lookup)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range vars {
		got[v.Name] = v.Value
	}
	want := map[string]string{
		"APP_ENV":    "dev",
		"APP_SECRET": "s3cr$t # not a comment",
		"EMPTY":      "",
		"SPACED":     "value",
		"QUOTED":     "line1\nline2 \"q\" $5 dev",
		"CONCAT":     "ab cddev",
		"URL":        "mysql://user:p%40ss@127.0.0.1:3306/db?serverVersion=8&charset=utf8mb4",
		"PATH_REF":   "/home/app/var",
		"DEFAULTED":  "fallback/x",
		"NEW_VAR":    "created",
		"ASSIGNED":   "created",
		"UNSET_REF":  "[]",
		"ESCAPED":    "a b$c",
		"MULTI":      "first\nsecond",
		"DOLLAR":     "cost$",
		"LAST":       "end",
	}
	if !reflect.DeepEqual(got, want) {
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s = %q, want %q", k, got[k], v)
			}
		}
		t.Fatalf("got %d vars, want %d", len(got), len(want))
	}
}

func TestParseErrors(t *testing.T) {
	tests := map[string]struct {
		content string
		line    int
		want    string
	}{
		"space in value":       {"A=1\nB=hello world", 2, "surrounded by quotes"},
		"space before value":   {"A= b", 1, "whitespace is not supported"},
		"space before equals":  {"A =b", 1, "missing ="},
		"no equals":            {"JUSTNAME", 1, "missing ="},
		"bad name":             {"1A=b", 1, "invalid character"},
		"unclosed single":      {"A='x", 1, "closing single quote"},
		"unclosed double":      {"A=1\n\nB=\"x\ny", 3, "closing double quote"},
		"command substitution": {"A=$(whoami)", 1, "not supported"},
		"unclosed brace":       {"A=${B", 1, "unclosed braces"},
		"nested default":       {"A=${B:-${C}}", 1, "unsupported character"},
	}
	for name, tt := range tests {
		_, err := Parse(tt.content, nil)
		var fe *FormatError
		if !errors.As(err, &fe) {
			t.Errorf("%s: err = %v, want a FormatError", name, err)
			continue
		}
		if fe.Line != tt.line || !strings.Contains(fe.Message, tt.want) {
			t.Errorf("%s: got line %d %q, want line %d mentioning %q", name, fe.Line, fe.Message, tt.line, tt.want)
		}
	}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// isolate makes the variables used by a test absent, and restores the
// environment afterwards.
func isolate(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range append(names, trackingVar, "APP_ENV") {
		if old, ok := os.LookupEnv(name); ok {
			t.Cleanup(func() { os.Setenv(name, old) })
		} else {
			t.Cleanup(func() { os.Unsetenv(name) })
		}
		os.Unsetenv(name)
	}
}

func TestBootEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "APP_ENV=dev\nDB=from-env\nONLY_BASE=base\nREAL=from-file\n")
	write(t, dir, ".env.local", "DB=from-local\nLOCAL_ONLY=1\n")
	write(t, dir, ".env.dev", "DB=from-dev\nDEV_ONLY=1\n")
	write(t, dir, ".env.dev.local", "DB=from-dev-local\n")
	write(t, dir, ".env.test", "DB=from-test\n")
	write(t, dir, ".env.prod", "DB=from-prod\n")

	isolate(t, "DB", "ONLY_BASE", "REAL", "LOCAL_ONLY", "DEV_ONLY")
	os.Setenv("REAL", "from-real-env")

	env, err := BootEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if env != "dev" || os.Getenv("DB") != "from-dev-local" || os.Getenv("ONLY_BASE") != "base" || os.Getenv("LOCAL_ONLY") != "1" {
		t.Fatalf("env=%s DB=%s ONLY_BASE=%s LOCAL_ONLY=%s tracked=%s", env, os.Getenv("DB"), os.Getenv("ONLY_BASE"), os.Getenv("LOCAL_ONLY"), os.Getenv(trackingVar))
	}
	if os.Getenv("REAL") != "from-real-env" {
		t.Fatal("a real environment variable must never be overwritten")
	}

	// Booting again in the same process picks up edited files: values that
	// came from a .env file may be replaced, real variables still may not.
	write(t, dir, ".env.dev.local", "DB=edited\nREAL=edited\n")
	if _, err := BootEnv(dir, ""); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DB") != "edited" || os.Getenv("REAL") != "from-real-env" {
		t.Fatalf("DB=%s REAL=%s", os.Getenv("DB"), os.Getenv("REAL"))
	}

	// A variable set by the program itself (--env) is protected from then on.
	os.Setenv("DB", "from-flag")
	if err := Protect("DB"); err != nil {
		t.Fatal(err)
	}
	if _, err := BootEnv(dir, ""); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DB") != "from-flag" {
		t.Fatalf("a protected variable was overwritten: DB=%s", os.Getenv("DB"))
	}

	// A new process started with APP_ENV=test: the real variable wins over
	// the APP_ENV of .env, and .env.local is skipped.
	for name := range tracked() {
		os.Unsetenv(name)
	}
	os.Unsetenv(trackingVar)
	os.Unsetenv("DB")
	os.Setenv("APP_ENV", "test")
	env, err = BootEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if env != "test" || os.Getenv("DB") != "from-test" {
		t.Fatalf("env=%s DB=%s", env, os.Getenv("DB"))
	}
	if _, set := os.LookupEnv("LOCAL_ONLY"); set {
		t.Fatal(".env.local must be ignored in the test environment")
	}
}

func TestBootEnvWithoutFilesAndWithErrors(t *testing.T) {
	isolate(t, "X")
	dir := t.TempDir()
	env, err := BootEnv(dir, "prod")
	if err != nil || env != "prod" || os.Getenv("APP_ENV") != "prod" {
		t.Fatalf("env=%s err=%v", env, err)
	}

	write(t, dir, ".env", "X=1\nBROKEN LINE\n")
	os.Unsetenv("APP_ENV")
	_, err = BootEnv(dir, "")
	var fe *FormatError
	if !errors.As(err, &fe) || fe.Line != 2 || !strings.HasSuffix(fe.Path, ".env") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), ".env:2:") {
		t.Fatalf("the error must locate the problem: %v", err)
	}
	if err := Load(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("Load of a missing file must fail")
	}
}
