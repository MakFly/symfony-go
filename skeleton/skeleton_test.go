package skeleton

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blog")
	source := SourceDir()
	if source == "" {
		t.Fatal("SourceDir must find the framework when tests run from its sources")
	}
	if err := Install(dir, Options{FrameworkPath: source}); err != nil {
		t.Fatal(err)
	}

	mod := read(t, dir, "go.mod")
	if !strings.HasPrefix(mod, "module app\n") || !strings.Contains(mod, "replace "+FrameworkModule+" => ") {
		t.Fatalf("unexpected go.mod:\n%s", mod)
	}
	// Import paths are rewritten everywhere, the framework's are untouched.
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if content := read(t, path); strings.Contains(content, "skeleton/app") {
			t.Errorf("%s still imports the skeleton", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if main := read(t, dir, "main.go"); !strings.Contains(main, `"app/src"`) || !strings.Contains(main, `"`+FrameworkModule+`/framework"`) {
		t.Fatalf("unexpected main.go:\n%s", main)
	}

	// Each application gets its own secret.
	secret := regexp.MustCompile(`(?m)^APP_SECRET=([0-9a-f]{64})$`).FindStringSubmatch(read(t, dir, ".env"))
	if secret == nil {
		t.Fatalf("no generated APP_SECRET in .env:\n%s", read(t, dir, ".env"))
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := Install(other, Options{FrameworkPath: source}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(t, other, ".env"), secret[1]) {
		t.Fatal("two applications must not share a secret")
	}

	info, err := os.Stat(filepath.Join(dir, "bin", "console"))
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("bin/console must be executable: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "var")); err == nil {
		t.Fatal("runtime files must not be installed")
	}
	// The database driver file is installed as Go source.
	driver := read(t, dir, "config", "packages", "database_driver.go")
	if !strings.Contains(driver, `import _ "modernc.org/sqlite"`) {
		t.Fatalf("unexpected driver file:\n%s", driver)
	}
	if _, err := os.Stat(filepath.Join(dir, "config", "packages", "database_driver.go.tmpl")); err == nil {
		t.Fatal("the .tmpl file must not be left behind")
	}
	if _, err := os.Stat(filepath.Join(dir, "templates", "base.html.tmpl")); err != nil {
		t.Fatal("HTML templates keep their .tmpl extension")
	}

	if testing.Short() {
		t.Skip("skipping the build of the generated application in short mode")
	}
	// The real proof: the generated application builds and its tests pass.
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s failed: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	output := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		// The application must be configured by its own .env files, not by
		// what happens to be defined where the tests run.
		for _, variable := range os.Environ() {
			name, _, _ := strings.Cut(variable, "=")
			if name != "APP_ENV" && name != "DATABASE_URL" && name != "APP_SECRET" && name != "SYMFONY_DOTENV_VARS" {
				cmd.Env = append(cmd.Env, variable)
			}
		}
		cmd.Env = append(cmd.Env, "GOFLAGS=-mod=mod", "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %s failed: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	// Downloads the database driver the first time: this needs the network.
	run("mod", "tidy")
	run("vet", "./...")

	// The tests of the application must really run against a database, not
	// be skipped as they are inside the framework module.
	tests := output("test", "-count=1", "-v", "./...")
	for _, name := range []string{"TestHomepage", "TestBlog", "TestCreatePostRejectsBadInput", "TestEachTestStartsFromAnEmptyDatabase", "TestGreetCommand"} {
		if !strings.Contains(tests, "--- PASS: "+name) {
			t.Errorf("%s did not pass in the generated application:\n%s", name, tests)
		}
	}
	if strings.Contains(tests, "--- SKIP") {
		t.Errorf("tests were skipped in the generated application:\n%s", tests)
	}

	// The console of the generated application, on its real database file.
	if out := output("run", ".", "migrations:status"); !strings.Contains(out, "pending") {
		t.Errorf("migrations:status before migrating:\n%s", out)
	}
	if out := output("run", ".", "migrations:migrate", "--no-interaction"); !strings.Contains(out, "Successfully executed 1 migration") {
		t.Errorf("migrations:migrate:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "var", "data.db")); err != nil {
		t.Errorf("the SQLite database must be created in var/: %v", err)
	}
	if out := output("run", ".", "migrations:migrate", "--no-interaction"); !strings.Contains(out, "nothing to migrate") {
		t.Errorf("second migrations:migrate:\n%s", out)
	}
	if out := output("run", ".", "migrations:rollback", "--no-interaction"); !strings.Contains(out, "Reverted 20261204000000") {
		t.Errorf("migrations:rollback:\n%s", out)
	}
	if out := output("run", ".", "migrations:status"); !strings.Contains(out, "pending") {
		t.Errorf("migrations:status after the rollback:\n%s", out)
	}
	if out := output("run", ".", "debug:router"); !strings.Contains(out, "blog_show") || !strings.Contains(out, "/blog/{slug}") {
		t.Errorf("debug:router:\n%s", out)
	}
}

func TestInstallRequiringAPublishedVersion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	if err := Install(dir, Options{FrameworkVersion: "v0.3.1"}); err != nil {
		t.Fatal(err)
	}
	// What a release of the installer writes: the exact version, and no
	// path of the machine that built it.
	want := "module app\n\ngo 1.25\n\nrequire " + FrameworkModule + " v0.3.1\n"
	if got := read(t, dir, "go.mod"); got != want {
		t.Fatalf("go.mod:\n%s\nwant:\n%s", got, want)
	}

	for name, opts := range map[string]Options{
		"no version and no path": {},
		"latest":                 {FrameworkVersion: "latest"},
		"no v prefix":            {FrameworkVersion: "0.3.1"},
		"go.mod injection":       {FrameworkVersion: "v0.3.1\nreplace x => /tmp/evil"},
		"spaces":                 {FrameworkVersion: "v0.3.1 // indirect"},
	} {
		target := filepath.Join(t.TempDir(), "x")
		if err := Install(target, opts); err == nil {
			t.Errorf("%s: expected an error", name)
		}
		if _, err := os.Stat(target); err == nil {
			t.Errorf("%s: nothing must be created", name)
		}
	}
}

func TestInstallRefusesUnsafeTargets(t *testing.T) {
	source := SourceDir()

	occupied := t.TempDir()
	if err := os.WriteFile(filepath.Join(occupied, "keep.txt"), []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Install(occupied, Options{FrameworkPath: source}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("err = %v", err)
	}
	if read(t, occupied, "keep.txt") != "precious" {
		t.Fatal("an existing file was touched")
	}
	if entries, _ := os.ReadDir(occupied); len(entries) != 1 {
		t.Fatalf("files were added to a non-empty directory: %v", entries)
	}

	for _, module := range []string{"../evil", "has space", `quote"`, "-flag"} {
		target := filepath.Join(t.TempDir(), "x")
		if err := Install(target, Options{Module: module, FrameworkPath: source}); err == nil {
			t.Errorf("module %q must be refused", module)
		}
		if _, err := os.Stat(target); err == nil {
			t.Errorf("module %q: nothing must be created", module)
		}
	}

	// A failure after the directory was created cleans up.
	target := filepath.Join(t.TempDir(), "y")
	if err := Install(target, Options{FrameworkPath: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("a missing framework path must be an error")
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("nothing must be left behind")
	}

	// An existing empty directory is accepted.
	empty := t.TempDir()
	if err := Install(empty, Options{Module: "example.com/shop", FrameworkPath: source}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, empty, "src", "kernel.go"), `"example.com/shop/config"`) {
		t.Fatal("custom module path not applied")
	}
}
