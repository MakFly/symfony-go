package databasebundle_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/framework"
)

// The framework module links no database driver, so what can be checked
// here is that every misconfiguration stops the boot with a message saying
// what to do. The bundle working against a real database — connection,
// repositories, the migration commands — is covered by the application
// that skeleton.TestInstall generates, and the database package itself by
// the database/sqlitetest module.
func TestMisconfigurationStopsTheBoot(t *testing.T) {
	file := func(content string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(content)} }
	tests := map[string]struct {
		configure func(*databasebundle.Config)
		want      string
	}{
		"no url":             {func(cfg *databasebundle.Config) { cfg.URL = "" }, "is DATABASE_URL defined"},
		"unsupported scheme": {func(cfg *databasebundle.Config) { cfg.URL = "oracle://scott:tiger@db/orcl" }, "unsupported database scheme"},
		"no driver":          {func(cfg *databasebundle.Config) { cfg.URL = "postgresql://app:s3cret@db/app" }, `import _ "github.com/jackc/pgx/v5/stdlib"`},
		"unknown driver":     {func(cfg *databasebundle.Config) { cfg.URL = "sqlite::memory:"; cfg.Driver = "nope" }, `"nope" is not registered`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DATABASE_URL", "")
			kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
				return []framework.Bundle{framework.NewBundle(), databasebundle.New(func(cfg *databasebundle.Config) {
					cfg.MigrationsFS = fstest.MapFS{"20260101000000_x.up.sql": file("SELECT 1")}
					tt.configure(cfg)
				})}
			}})
			err := kernel.Boot()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "tiger") {
				t.Fatalf("the error leaks the password of the URL: %v", err)
			}
			// A kernel that failed to boot has nothing to shut down.
			if err := kernel.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}

	bare := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
		return []framework.Bundle{databasebundle.New()}
	}})
	if err := bare.Boot(); err == nil || !strings.Contains(err.Error(), "DatabaseBundle needs FrameworkBundle") {
		t.Fatalf("err = %v", err)
	}
}
