// Package pgtest runs the database package against a real PostgreSQL server.
//
// It is a separate module because it needs a driver, which the framework
// module must not depend on. The tests need a server and the right to create
// databases on it:
//
//	docker run -d -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55432:5432 postgres:17-alpine
//	TEST_POSTGRES_URL=postgresql://postgres:postgres@127.0.0.1:55432/postgres go test ./...
//
// Without TEST_POSTGRES_URL they are skipped; with REQUIRE_POSTGRES=1 (the
// CI sets it) a missing server is a failure instead.
package pgtest
