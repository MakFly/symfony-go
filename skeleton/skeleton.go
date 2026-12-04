// Package skeleton holds the application skeleton and installs it: what
// `symfony new` does for a Symfony project.
//
// The skeleton lives in the app directory as a regular part of this module,
// so that it is compiled and vetted with the framework. Installing it
// copies the files and rewrites its import paths to the module of the new
// application ("app" by default — Symfony's App\ namespace).
//
// One file is not compiled here: the import of the database driver
// (database_driver.go.tmpl), because the framework module depends on the
// standard library only. The tests of the skeleton therefore need a
// generated application to run: TestInstall generates one and runs them.
package skeleton

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

//go:embed all:app
var files embed.FS

const (
	// FrameworkModule is the module path of the framework.
	FrameworkModule = "github.com/MakFly/symfony-go"
	skeletonImport  = FrameworkModule + "/skeleton/app"
	goVersion       = "1.25"
)

// Options configures an installation. The application gets the framework
// either from a published version or from a local directory:
//
//   - FrameworkVersion alone: go.mod requires that version, which Go
//     downloads. This is what an installed release of the CLI does.
//   - FrameworkPath: go.mod points at that directory with a replace
//     directive. This is for working on the framework itself.
type Options struct {
	// Module is the Go module path of the new application. Default "app".
	Module string
	// FrameworkVersion is the version of the framework to require, such as
	// "v0.1.0". It is mandatory unless FrameworkPath is set.
	FrameworkVersion string
	// FrameworkPath, when set, makes the application use the framework
	// from this local directory instead of downloading it.
	FrameworkPath string
}

var versionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

var modulePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~/-]*$`)

// SourceDir returns the directory of the framework sources this binary was
// built from, when it still exists on this machine. It lets an application
// created by a locally built installer use the local framework.
func SourceDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	root := filepath.Dir(filepath.Dir(file))
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil || !bytes.Contains(data, []byte("module "+FrameworkModule+"\n")) {
		return ""
	}
	return root
}

// Install creates a new application in dir, which must not exist or must be
// an empty directory. On failure, what was created is removed.
func Install(dir string, opts Options) (err error) {
	if opts.Module == "" {
		opts.Module = "app"
	}
	if !modulePattern.MatchString(opts.Module) || strings.Contains(opts.Module, "..") {
		return fmt.Errorf("%q is not a valid Go module path", opts.Module)
	}
	switch {
	case opts.FrameworkVersion == "" && opts.FrameworkPath != "":
		// A placeholder: the replace directive decides what is used.
		opts.FrameworkVersion = "v0.0.0"
	case opts.FrameworkVersion == "":
		return errors.New("no framework version to require: this build of the installer is not a release; give a version, or the path of a local checkout")
	case !versionPattern.MatchString(opts.FrameworkVersion):
		// Written verbatim into go.mod: anything else would break the file.
		return fmt.Errorf("%q is not a valid framework version; expected something like v0.1.0", opts.FrameworkVersion)
	}
	if opts.FrameworkPath != "" {
		abs, err := filepath.Abs(opts.FrameworkPath)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(abs, "go.mod")); err != nil {
			return fmt.Errorf("%s does not contain the framework (no go.mod found)", abs)
		}
		opts.FrameworkPath = abs
	}

	created := false
	entries, statErr := os.ReadDir(dir)
	switch {
	case errors.Is(statErr, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		created = true
	case statErr != nil:
		return statErr
	case len(entries) > 0:
		return fmt.Errorf("the directory %s is not empty", dir)
	}
	defer func() {
		if err == nil {
			return
		}
		// Leave nothing half-installed behind.
		if created {
			_ = os.RemoveAll(dir)
			return
		}
		if leftovers, rerr := os.ReadDir(dir); rerr == nil {
			for _, entry := range leftovers {
				_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
			}
		}
	}()

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("cannot generate APP_SECRET: %w", err)
	}

	err = fs.WalkDir(files, "app", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(name, "app"), "/")
		if rel == "" {
			return nil
		}
		// Runtime files of a skeleton that was run in place.
		if rel == "var" || strings.HasPrefix(rel, "var/") || rel == ".env.local" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// A file that must not be compiled as part of the framework module
		// — it imports the database driver, which the framework does not
		// depend on — is stored as .go.tmpl and becomes a .go file here.
		if strings.HasSuffix(rel, ".go.tmpl") {
			rel = strings.TrimSuffix(rel, ".tmpl")
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := files.ReadFile(name)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		switch {
		case strings.HasSuffix(rel, ".go"):
			data = bytes.ReplaceAll(data, []byte(`"`+skeletonImport+`/`), []byte(`"`+opts.Module+`/`))
			data = bytes.ReplaceAll(data, []byte(`"`+skeletonImport+`"`), []byte(`"`+opts.Module+`"`))
		case rel == ".env":
			data = bytes.Replace(data, []byte("APP_SECRET=\n"), []byte("APP_SECRET="+hex.EncodeToString(secret)+"\n"), 1)
		case path.Dir(rel) == "bin":
			mode = 0o755
		}
		return os.WriteFile(target, data, mode)
	})
	if err != nil {
		return fmt.Errorf("cannot write the application: %w", err)
	}

	var mod strings.Builder
	fmt.Fprintf(&mod, "module %s\n\ngo %s\n\nrequire %s %s\n", opts.Module, goVersion, FrameworkModule, opts.FrameworkVersion)
	if opts.FrameworkPath != "" {
		fmt.Fprintf(&mod, "\nreplace %s => %s\n", FrameworkModule, filepath.ToSlash(opts.FrameworkPath))
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod.String()), 0o644); err != nil {
		return fmt.Errorf("cannot write go.mod: %w", err)
	}
	return nil
}
