// Package mysqltest runs the database package against a real MySQL or
// MariaDB server.
//
// It is a separate module because it needs a driver, which the framework
// module must not depend on. The tests need a server and the right to create
// databases on it:
//
//	docker run -d -e MYSQL_ROOT_PASSWORD=root -p 127.0.0.1:53306:3306 mysql:8.4
//	TEST_MYSQL_URL=mysql://root:root@127.0.0.1:53306/mysql go test ./...
//
// Without TEST_MYSQL_URL they are skipped; with REQUIRE_MYSQL=1 (the CI sets
// it) a missing server is a failure instead.
package mysqltest
