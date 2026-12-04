// Package sqlitetest runs the database package against a real SQLite
// database.
//
// It is a separate Go module on purpose: the framework module depends on
// the standard library only, and these tests need a database driver. Run
// them with:
//
//	cd database/sqlitetest && go test ./...
package sqlitetest
