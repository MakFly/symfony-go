module interop

go 1.25.0

require (
	github.com/MakFly/symfony-go v0.1.4
	github.com/MakFly/symfony-go/messenger/amqptransport v0.0.0
)

require github.com/rabbitmq/amqp091-go v1.17.0 // indirect

replace (
	github.com/MakFly/symfony-go => ../../../..
	github.com/MakFly/symfony-go/messenger/amqptransport => ../..
)
