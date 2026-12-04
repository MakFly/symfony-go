#!/usr/bin/env bash
# Runs the example end to end and checks its outcome:
#
#   Symfony PHP  --OrderPaid-->  Symfony Go  --HTTP-->  provider
#   Symfony PHP  <--ReceiptSent--  Symfony Go
#
# Both applications are real: the PHP one is built from the official Symfony
# skeleton. It needs Docker; the first run downloads and builds the images.
#
#   ./run.sh               run on PostgreSQL and tear down
#   DB=mysql ./run.sh      run on MySQL
#   SYMFONY=7.4 ./run.sh   build the PHP application on Symfony 7.4
#   KEEP=1 ./run.sh        leave the containers up to look around
set -euo pipefail
cd "$(dirname "$0")"

# SYMFONY=7.4 builds the PHP application on that version of Symfony instead
# of the latest stable one.
SYMFONY=${SYMFONY:-}
export SYMFONY_CONSTRAINT=${SYMFONY:+$SYMFONY.*}

DB=${DB:-postgres}
case "$DB" in
    postgres)
        files=(-f compose.yaml)
        sql() { compose exec -T database psql -U app -d app -At -c "$1"; }
        type_of_message="headers::json->>'type'"
        now_utc="NOW() AT TIME ZONE 'UTC'"
        # The JSON text "App\\Message\\NotForGo", as a SQL literal.
        unknown_class='App\\Message\\NotForGo'
        ;;
    mysql)
        files=(-f compose.yaml -f compose.mysql.yaml)
        sql() { compose exec -T database mysql -uapp -papp app --batch --raw --skip-column-names -e "$1" 2>/dev/null; }
        type_of_message="JSON_UNQUOTE(JSON_EXTRACT(headers, '\$.type'))"
        now_utc="UTC_TIMESTAMP()"
        # MySQL reads a backslash in a literal as an escape: doubled again.
        unknown_class='App\\\\Message\\\\NotForGo'
        ;;
    *)
        echo "DB must be postgres or mysql, got \"$DB\"" >&2
        exit 2
        ;;
esac

compose() { docker compose --progress quiet "${files[@]}" --profile tools "$@"; }
php() { compose run --rm -T php "$@"; }
goapp() { compose run --rm -T go "$@"; }
provider_stats() { compose run --rm -T --entrypoint php php -r 'echo file_get_contents("http://provider:8080/stats");'; }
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

step "Building and starting, on $DB"
compose build --quiet
# Which Symfony the image really holds: read from the application itself, so
# that the result is never attributed to a version that was not run.
symfony_version=$(compose run --rm -T --no-deps php --version | head -n 1)
printf '  %s\n' "$symfony_version"
if [ -n "$SYMFONY" ]; then
    case "$symfony_version" in
        "Symfony v$SYMFONY."* | "Symfony $SYMFONY."*) ;;
        *) printf '\nFAIL: asked for Symfony %s, the image holds "%s"\n' "$SYMFONY" "$symfony_version" >&2; exit 1 ;;
    esac
fi
compose down --volumes --remove-orphans >/dev/null 2>&1 || true
compose up -d --wait database provider >/dev/null
sql "CREATE TABLE order_receipts (order_id INT PRIMARY KEY, receipt_id VARCHAR(64) NOT NULL)" >/dev/null

step "1. Symfony PHP publishes OrderPaid; its Doctrine transport creates the table"
php app:order:pay 42
expect "one message waits in the queue of the Go service" \
    "$(sql "SELECT CONCAT(queue_name, ' ', $type_of_message) FROM messenger_messages")" 'go App\Message\OrderPaid'

step "2. Symfony Go consumes it, calls the provider, publishes ReceiptSent"
goapp messenger:consume go --stop-when-empty -v
expect "the provider was called twice for the order (unavailable, then ok) and issued one receipt" \
    "$(provider_stats)" '{"calls":{"order-42":2},"receipts":{"order-42":"rcpt_42"}}'
expect "the answer waits in the queue of the PHP application, in Symfony's format" \
    "$(sql "SELECT CONCAT(queue_name, ' ', $type_of_message, ' ', body) FROM messenger_messages")" 'php App\Message\ReceiptSent {"orderId":42,"receiptId":"rcpt_42"}'

step "3. Symfony PHP consumes ReceiptSent"
php messenger:consume php --limit=1 --time-limit=30 -v
expect "the PHP handler stored the receipt" "$(sql "SELECT receipt_id FROM order_receipts WHERE order_id = 42")" "rcpt_42"
expect "nothing is left in any queue" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"

step "4. The other way round: Symfony Go creates the table, Symfony PHP uses it"
sql "DROP TABLE messenger_messages" >/dev/null
goapp messenger:consume go --stop-when-empty >/dev/null
expect "the Go service created the table" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"
php app:order:pay 43
goapp messenger:consume go --stop-when-empty
php messenger:consume php --limit=1 --time-limit=30
expect "the second order went through the table created by Go" "$(sql "SELECT receipt_id FROM order_receipts WHERE order_id = 43")" "rcpt_43"
expect "both receipts are stored" "$(sql "SELECT COUNT(*) FROM order_receipts")" "2"
expect "nothing is left in any queue" "$(sql "SELECT COUNT(*) FROM messenger_messages")" "0"

step "5. A message the Go service does not know is parked, readable by PHP"
sql "INSERT INTO messenger_messages (body, headers, queue_name, created_at, available_at) VALUES ('{\"a\":1}', '{\"type\":\"$unknown_class\",\"Content-Type\":\"application/json\"}', 'go', $now_utc, $now_utc)" >/dev/null
goapp messenger:consume go --stop-when-empty >/dev/null 2>&1 || true
expect "it left the queue of the Go service for the failure queue, with its class" \
    "$(sql "SELECT CONCAT(queue_name, ' ', $type_of_message) FROM messenger_messages")" 'failed App\Message\NotForGo'

printf '\nThe example passed on %s.\n' "$DB"
