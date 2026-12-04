#!/usr/bin/env bash
# Runs the example end to end and checks its outcome:
#
#   Symfony PHP  --OrderPaid-->  Symfony Go  --HTTP-->  provider
#   Symfony PHP  <--ReceiptSent--  Symfony Go
#
# Both applications are real: the PHP one is built from the official Symfony
# skeleton. It needs Docker; the first run downloads and builds the images.
#
#   ./run.sh           run and tear down
#   KEEP=1 ./run.sh    leave the containers up to look around
set -euo pipefail
cd "$(dirname "$0")"

compose() { docker compose --progress quiet --profile tools "$@"; }
php() { compose run --rm -T php "$@"; }
goapp() { compose run --rm -T go "$@"; }
sql() { compose exec -T postgres psql -U app -d app -At -c "$1"; }
step() { printf '\n== %s\n' "$*"; }
fail() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }
expect() { # description, actual, expected
    [ "$2" = "$3" ] || fail "$1: got \"$2\", expected \"$3\""
    printf '  ok    %s\n' "$1"
}

cleanup() {
    if [ -z "${KEEP:-}" ]; then
        compose down --volumes --remove-orphans >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT

step "Building and starting"
compose build --quiet
compose down --volumes --remove-orphans >/dev/null 2>&1 || true
compose up -d --wait postgres provider >/dev/null
sql "CREATE TABLE order_receipts (order_id INT PRIMARY KEY, receipt_id TEXT NOT NULL)" >/dev/null

step "1. Symfony PHP publishes OrderPaid; its Doctrine transport creates the table"
php app:order:pay 42
expect "one message waits in the queue of the Go service" \
    "$(sql "SELECT queue_name || ' ' || (headers::json->>'type') FROM messenger_messages")" 'go App\Message\OrderPaid'

step "2. Symfony Go consumes it, calls the provider, publishes ReceiptSent"
goapp messenger:consume go --stop-when-empty -v
expect "the provider was called twice for the order (unavailable, then ok) and issued one receipt" \
    "$(compose exec -T postgres wget -qO- http://provider:8080/stats)" '{"calls":{"order-42":2},"receipts":{"order-42":"rcpt_42"}}'
expect "the answer waits in the queue of the PHP application, in Symfony's format" \
    "$(sql "SELECT queue_name || ' ' || (headers::json->>'type') || ' ' || body FROM messenger_messages")" 'php App\Message\ReceiptSent {"orderId":42,"receiptId":"rcpt_42"}'

step "3. Symfony PHP consumes ReceiptSent"
php messenger:consume php --limit=1 --time-limit=30 -v
expect "the PHP handler stored the receipt" "$(sql "SELECT order_id || ' ' || receipt_id FROM order_receipts")" "42 rcpt_42"
expect "nothing is left in any queue" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"

step "4. The other way round: Symfony Go creates the table, Symfony PHP uses it"
sql "DROP TABLE messenger_messages" >/dev/null
goapp messenger:consume go --stop-when-empty >/dev/null
expect "the Go service created the table" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"
php app:order:pay 43
goapp messenger:consume go --stop-when-empty
php messenger:consume php --limit=1 --time-limit=30
expect "the second order went through the table created by Go" \
    "$(sql "SELECT string_agg(order_id || ' ' || receipt_id, ', ' ORDER BY order_id) FROM order_receipts")" "42 rcpt_42, 43 rcpt_43"
expect "nothing is left in any queue" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"

step "5. A message the Go service does not know is parked, readable by PHP"
sql "INSERT INTO messenger_messages (body, headers, queue_name, created_at, available_at) VALUES ('{\"a\":1}', '{\"type\":\"App\\\\Message\\\\NotForGo\",\"Content-Type\":\"application/json\"}', 'go', NOW() AT TIME ZONE 'UTC', NOW() AT TIME ZONE 'UTC')" >/dev/null
goapp messenger:consume go --stop-when-empty >/dev/null 2>&1 || true
expect "it left the queue of the Go service for the failure queue, with its class" \
    "$(sql "SELECT queue_name || ' ' || (headers::json->>'type') FROM messenger_messages")" 'failed App\Message\NotForGo'

printf '\nThe example passed.\n'
