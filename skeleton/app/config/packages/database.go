package packages

import (
	"os"

	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/skeleton/app/migrations"
)

// Database configures the DatabaseBundle.
// Symfony: config/packages/doctrine.yaml.
func Database(cfg *databasebundle.Config) {
	// sqlite:var/data.db, postgresql://user:password@host:5432/name,
	// mysql://user:password@host:3306/name
	cfg.URL = os.Getenv("DATABASE_URL")
	cfg.MigrationsFS = migrations.FS
}
