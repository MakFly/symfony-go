// Package databasebundle integrates the database component into the
// framework: the connection described by DATABASE_URL as a service, the
// migrations, and their console commands.
// Symfony: DoctrineBundle and DoctrineMigrationsBundle.
//
//	func Database(cfg *databasebundle.Config) {
//		cfg.URL = os.Getenv("DATABASE_URL")
//		cfg.MigrationsFS = migrations.FS
//	}
//
// The application imports the database/sql driver it uses; the framework
// ships none.
package databasebundle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
)

// BundleName is the name of the bundle, for framework.Requirer.
const BundleName = "DatabaseBundle"

// Config is the configuration of the bundle.
// Symfony: config/packages/doctrine.yaml.
type Config struct {
	// URL describes the database. Default: the DATABASE_URL environment
	// variable. A relative SQLite file is relative to the project.
	URL string
	// Driver forces the database/sql driver, when several are imported.
	Driver string
	// MaxOpenConns, MaxIdleConns and ConnMaxLifetime size the connection
	// pool. Zero keeps the database/sql defaults.
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	// MigrationsFS holds the SQL migration files, usually embedded:
	// <version>_<description>.up.sql and .down.sql.
	MigrationsFS fs.FS
	// Migrations are migrations written in Go, added to those of the files.
	Migrations []database.Migration
	// LogQueries logs every statement at debug level, without its
	// arguments. Default: on in debug mode.
	LogQueries *bool
}

// Bundle is the DatabaseBundle.
type Bundle struct {
	configure []func(*Config)
	db        *database.DB
	logging   bool
}

// New creates the bundle. Register it after the FrameworkBundle.
func New(configure ...func(*Config)) *Bundle {
	return &Bundle{configure: configure}
}

// Name implements framework.Bundle.
func (*Bundle) Name() string { return BundleName }

// Requires implements framework.Requirer.
func (*Bundle) Requires() []string { return []string{framework.BundleName} }

// Build implements framework.Bundle. It prepares the connection pool but
// does not connect: an unreachable database is reported by the first query,
// so that console commands keep working while the database is down.
func (db *Bundle) Build(b *di.Builder, k *framework.Kernel) error {
	cfg := Config{URL: os.Getenv("DATABASE_URL")}
	for _, configure := range db.configure {
		configure(&cfg)
	}
	db.logging = k.IsDebug()
	if cfg.LogQueries != nil {
		db.logging = *cfg.LogQueries
	}

	conn, err := database.Open(cfg.URL,
		database.WithBaseDir(k.ProjectDir()),
		database.WithDriver(cfg.Driver),
		database.WithPool(cfg.MaxOpenConns, cfg.MaxIdleConns, cfg.ConnMaxLifetime),
	)
	if err != nil {
		return err
	}
	db.db = conn

	migrations := append([]database.Migration(nil), cfg.Migrations...)
	if cfg.MigrationsFS != nil {
		fromFiles, err := database.MigrationsFromFS(cfg.MigrationsFS)
		if err != nil {
			_ = conn.Close()
			return err
		}
		migrations = append(migrations, fromFiles...)
	}
	migrator, err := database.NewMigrator(conn, migrations)
	if err != nil {
		_ = conn.Close()
		return err
	}

	b.Set(conn)
	b.Set(migrator)
	b.Register(newMigrateCommand, di.Named("console.command.migrations_migrate"))
	b.Register(newStatusCommand, di.Named("console.command.migrations_status"))
	b.Register(newRollbackCommand, di.Named("console.command.migrations_rollback"))
	return nil
}

// Boot implements framework.Booter.
func (db *Bundle) Boot(c *di.Container) error {
	if !db.logging {
		return nil
	}
	if logger, err := di.Get[*slog.Logger](c); err == nil {
		db.db.SetLogger(logger)
	}
	return nil
}

// Shutdown implements framework.Shutdowner: it closes the connections.
func (db *Bundle) Shutdown(context.Context) error {
	if db.db == nil {
		return nil
	}
	return db.db.Close()
}

func newMigrateCommand(migrator *database.Migrator, db *database.DB) console.Command {
	return console.NewCommand("migrations:migrate", "Execute the pending migrations", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		pending, err := migrator.Pending(ctx)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			io.Success("Already at the latest version: there is nothing to migrate.")
			return nil
		}
		// Changing a schema deserves a pause; -n skips it for deploys.
		proceed, err := io.Confirm(fmt.Sprintf("WARNING! You are about to execute %d migration%s on the %s database, which could result in schema changes and data loss. Are you sure you wish to continue?", len(pending), plural(len(pending)), db.Dialect()), true)
		if err != nil {
			return err
		}
		if !proceed {
			io.Warning("Migration cancelled.")
			return console.Exit(1)
		}
		applied, err := migrator.Up(ctx)
		for _, version := range applied {
			io.Text(fmt.Sprintf("<info>✔</info> %s", version))
		}
		if err != nil {
			// Say what did go through before the failure.
			return fmt.Errorf("%w (%d migration%s applied before the failure)", err, len(applied), plural(len(applied)))
		}
		io.Success(fmt.Sprintf("Successfully executed %d migration%s.", len(applied), plural(len(applied))))
		return nil
	}).SetAliases("doctrine:migrations:migrate")
}

func newStatusCommand(migrator *database.Migrator) console.Command {
	return console.NewCommand("migrations:status", "View the status of the migrations", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		statuses, err := migrator.Status(ctx)
		if err != nil {
			return err
		}
		if len(statuses) == 0 {
			io.Warning("No migration is registered: add SQL files to migrations/.")
			return nil
		}
		rows := make([][]string, 0, len(statuses))
		pending, unknown := 0, 0
		for _, s := range statuses {
			state, at := "<comment>pending</comment>", ""
			switch {
			case s.Unknown:
				state, unknown = "<error>unknown to this build</error>", unknown+1
			case s.Applied:
				state = "<info>migrated</info>"
			default:
				pending++
			}
			if !s.AppliedAt.IsZero() {
				at = s.AppliedAt.Local().Format("2006-01-02 15:04:05")
			}
			rows = append(rows, []string{s.Version, s.Description, state, at})
		}
		io.Table([]string{"Version", "Description", "Status", "Migrated at"}, rows)
		if unknown > 0 {
			io.Warning(fmt.Sprintf("%d migration%s recorded in the database %s unknown to this build: the binary is older than the schema.", unknown, plural(unknown), map[bool]string{true: "is", false: "are"}[unknown == 1]))
		}
		if pending > 0 {
			io.Note(fmt.Sprintf("%d migration%s pending: run migrations:migrate.", pending, plural(pending)))
		}
		return nil
	}).SetAliases("doctrine:migrations:status")
}

func newRollbackCommand(migrator *database.Migrator) console.Command {
	return console.NewCommand("migrations:rollback", "Revert the last migrations", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		steps, err := in.OptionInt("step")
		if err != nil || steps <= 0 {
			return errors.New(`option "step" must be a positive integer`)
		}
		proceed, err := io.Confirm(fmt.Sprintf("WARNING! You are about to revert the last %d migration%s, which will most likely lose data. Are you sure you wish to continue?", steps, plural(steps)), false)
		if err != nil {
			return err
		}
		if !proceed && in.IsInteractive() {
			io.Warning("Rollback cancelled.")
			return console.Exit(1)
		}
		reverted, err := migrator.Down(ctx, steps)
		for _, version := range reverted {
			io.Text(fmt.Sprintf("<info>✔</info> reverted %s", version))
		}
		if err != nil {
			return err
		}
		if len(reverted) == 0 {
			io.Success("No migration to revert.")
			return nil
		}
		io.Success(fmt.Sprintf("Reverted %s.", strings.Join(reverted, ", ")))
		return nil
	}).AddOption("step", "", console.ValueRequired, "Number of migrations to revert", "1")
}

func plural(n int) string {
	if n > 1 {
		return "s"
	}
	return ""
}
