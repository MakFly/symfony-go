// Package migrations embeds the SQL migrations in the binary, so that a
// deployed application carries the history of its schema.
// Symfony: the migrations/ directory of Doctrine Migrations.
//
// A migration is a pair of files named <version>_<description>.up.sql and
// .down.sql, the version being a timestamp. Apply the pending ones with
// bin/console migrations:migrate.
package migrations

import "embed"

// FS holds the SQL files of this directory.
//
//go:embed *.sql
var FS embed.FS
