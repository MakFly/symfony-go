# Symfony PHP and Symfony Go, together

A Symfony PHP application and a Symfony Go service exchanging messages through Symfony Messenger, with nothing between them but the database they share.

```
  ┌───────────────┐   OrderPaid     ┌──────────────────────┐                ┌──────────────┐
  │               │ ──────────────► │  messenger_messages  │ ─────────────► │              │      ┌────────────┐
  │  Symfony PHP  │                 │   queue_name = go    │                │  Symfony Go  │ ───► │  provider  │
  │               │                 ├──────────────────────┤                │              │ HTTP └────────────┘
  │               │ ◄────────────── │   queue_name = php   │ ◄───────────── │              │
  └───────────────┘   ReceiptSent   └──────────────────────┘                └──────────────┘
```

1. The PHP application marks an order as paid and dispatches `App\Message\OrderPaid`.
2. The Go service consumes it and asks a provider for a receipt. The provider is unavailable on the first call: the HTTP client retries, with the same idempotency key.
3. The Go service dispatches `App\Message\ReceiptSent`.
4. The PHP application consumes it and stores the receipt.

## Run it

It needs Docker. The first run builds the images, which takes a few minutes.

```sh
./run.sh             # runs the scenario on PostgreSQL, checks every step, tears down
DB=mysql ./run.sh    # the same on MySQL
SYMFONY=7.4 ./run.sh # against Symfony 7.4 instead of the latest stable version
KEEP=1 ./run.sh      # leaves the containers up
```

The script also checks the two orders in which the table can come to exist — created by Symfony's Doctrine transport and used by Go, then created by Go and used by Symfony — and that a message whose class the Go service does not know ends in the failure queue with its original content, where the PHP application can still read it.

With `KEEP=1`, drive it by hand:

```sh
docker compose --profile tools run --rm php app:order:pay 7
docker compose --profile tools run --rm go messenger:consume go --stop-when-empty -v
docker compose --profile tools run --rm php messenger:consume php --limit=1 -vv
docker compose exec database psql -U app -d app -c 'TABLE order_receipts'
docker compose --profile tools down --volumes
```

On MySQL, add `-f compose.yaml -f compose.mysql.yaml` after `docker compose`, and read the table with `mysql -uapp -papp app -e 'TABLE order_receipts'`.

## What is where

```
symfony-interop/
├── compose.yaml          PostgreSQL, the provider, and bin/console of each application
├── compose.mysql.yaml    replaces PostgreSQL with MySQL
├── run.sh                the scenario and its checks
├── php/
│   ├── Dockerfile        symfony/skeleton + messenger, doctrine-messenger, orm-pack, serializer-pack
│   └── overlay/          what is added to the skeleton:
│       ├── config/packages/messenger.yaml     the transports, with the JSON serializer
│       ├── src/Message/                       OrderPaid, ReceiptSent
│       ├── src/MessageHandler/                ReceiptSentHandler
│       └── src/Command/PayOrderCommand.php    app:order:pay
└── go/
    ├── app/main.go        the Symfony Go service: bundles, transports, the handler
    └── provider/main.go   a stand-in for the third party
```

## What makes it work

- **The same table.** Both sides use `doctrine://default?queue_name=…`. The Go transport claims a message with the conditions of Symfony's own query and `FOR UPDATE SKIP LOCKED`, so workers of both kinds can share a queue without taking the same message.
- **The same format.** On the PHP side each transport sets `serializer: messenger.transport.symfony_serializer`: the body is the message as JSON and the headers carry its class and its stamps. The default PHP serializer writes PHP's own format, which the Go side reports as undecodable instead of guessing.
- **The class mapping.** On the Go side, `messengerbundle.PHPClass[OrderPaid](cfg, "App\\Message\\OrderPaid")` and JSON tags named after the PHP properties.

## Limits

- Delivery is at least once: the provider call carries an idempotency key derived from the order for that reason.
- The clocks of the machines sharing a queue must be synchronized: like Symfony, the transport compares dates with the application's clock.
- On MySQL and MariaDB a schema change commits the transaction in progress, so the Go transport never creates the table inside one: let Symfony create it, or call `Setup` at start-up.
