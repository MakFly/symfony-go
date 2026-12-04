module github.com/MakFly/symfony-go/database/mysqltest

go 1.25.0

require (
	github.com/MakFly/symfony-go v0.0.0
	github.com/go-sql-driver/mysql v1.11.0
)

require filippo.io/edwards25519 v1.2.0 // indirect

replace github.com/MakFly/symfony-go => ../..
