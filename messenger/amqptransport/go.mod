module github.com/MakFly/symfony-go/messenger/amqptransport

go 1.25

require (
	github.com/MakFly/symfony-go v0.1.4
	github.com/rabbitmq/amqp091-go v1.17.0
)

// Local development: the framework of this repository. A release of this
// module requires a released version of the framework instead.
replace github.com/MakFly/symfony-go => ../..
