#!/usr/bin/env bash
# Checks that a real Symfony PHP application and a Symfony Go application
# exchange messages through RabbitMQ, both ways, delayed messages and retries
# included, whichever side declares the exchanges and queues first:
#
#   Symfony PHP  --OrderPaid, NotForGo-->  [to_go]    -->  Symfony Go
#   Symfony PHP  <--ReceiptSent----------  [from_go]  <--  Symfony Go
#                                          [failed]   <--  what Go cannot read
#
# It needs Docker; the first run builds the images, which takes minutes.
#
#   ./run.sh           run, check, tear down
#   KEEP=1 ./run.sh    leave the containers up to look around
set -euo pipefail
cd "$(dirname "$0")"

# SYMFONY=7.4 builds the PHP application on that version of Symfony instead
# of the latest stable one.
SYMFONY=${SYMFONY:-}
export SYMFONY_CONSTRAINT=${SYMFONY:+$SYMFONY.*}

LOG=$(mktemp)
compose() { docker compose --progress quiet --profile tools "$@"; }
# Every command's output is kept, to look for PRECONDITION_FAILED at the end.
php() { compose run --rm -T php "$@" 2>&1 | tee -a "$LOG"; return "${PIPESTATUS[0]}"; }
goapp() { compose run --rm -T go "$@" 2>&1 | tee -a "$LOG"; return "${PIPESTATUS[0]}"; }
rabbitctl() { compose exec -T rabbitmq rabbitmqctl -q --no-table-headers "$@"; }
queue_count() { rabbitctl list_queues name messages | awk -v q="$1" '$1 == q { print $2 }'; }
queue_names() { rabbitctl list_queues name | sort | tr '\n' ' ' | sed 's/ $//'; }

step() { printf '\n== %s\n' "$*"; }
fail() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }
expect() { # description, actual, expected
    [ "$2" = "$3" ] || fail "$1: got \"$2\", expected \"$3\""
    printf '  ok    %s\n' "$1"
}
contains() { # description, output, needle
    grep -qF -- "$3" <<<"$2" || fail "$1: \"$3\" not found in:
$2"
    printf '  ok    %s\n' "$1"
}
lacks() { # description, output, needle
    if grep -qF -- "$3" <<<"$2"; then fail "$1: \"$3\" found in:
$2"; fi
    printf '  ok    %s\n' "$1"
}
# elapsed <output> <order> <attempt>: the elapsed_ms printed by a handler.
elapsed() { grep -o "order=$2 attempt=$3 elapsed_ms=[0-9]*" <<<"$1" | head -n1 | sed 's/.*=//'; }
at_least() { # description, value, minimum
    [ -n "$2" ] && [ "$2" -ge "$3" ] || fail "$1: got \"$2\", expected at least $3"
    printf '  ok    %s (%s ms)\n' "$1" "$2"
}
no_precondition() {
    if grep -q "PRECONDITION_FAILED" "$LOG"; then fail "a declaration was refused by RabbitMQ: $(grep -m1 PRECONDITION_FAILED "$LOG")"; fi
    printf '  ok    no declaration was refused (PRECONDITION_FAILED)\n'
}
fresh_broker() {
    compose rm --stop --force --volumes rabbitmq >/dev/null 2>&1 || true
    compose up -d --wait rabbitmq >/dev/null
}

cleanup() {
    status=$?
    if [ "$status" -ne 0 ] && [ -s "$LOG" ]; then
        printf '\n-- last output of the applications:\n' >&2
        tail -n 40 "$LOG" >&2
    fi
    rm -f "$LOG"
    if [ -z "${KEEP:-}" ]; then
        compose down --volumes --remove-orphans >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT

step "Building the images and starting RabbitMQ"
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
fresh_broker

step "1. Symfony PHP declares the topology (messenger:setup-transports); Symfony Go uses it"
php messenger:setup-transports >/dev/null || fail "setup-transports"
expect "PHP declared its queues" "$(queue_names)" "failed from_go to_go"
php app:dispatch order 42 >/dev/null
out=$(goapp messenger:consume to_go --limit=1 --time-limit=30) || fail "Go consume: $out"
contains "Go received the OrderPaid PHP published" "$out" "GO received OrderPaid order=42 attempt=1"
no_precondition

step "2. Symfony Go publishes; Symfony PHP consumes"
goapp app:send receipt 42 >/dev/null
out=$(php messenger:consume from_go --limit=1 --time-limit=30) || fail "PHP consume: $out"
contains "PHP received the ReceiptSent Go published" "$out" "PHP received ReceiptSent order=42 attempt=1"

step "3. A message delayed by PHP reaches Go after its delay, not before"
php app:dispatch order 50 --delay=8000 >/dev/null
# Go delays by as much: it declares again the delay queue PHP created, which
# RabbitMQ accepts only with the same arguments.
goapp app:send order 51 --delay=8000 >/dev/null || fail "Go cannot use the delay queue of PHP"
out=$(goapp messenger:consume to_go --stop-when-empty) || fail "Go consume: $out"
lacks "nothing reaches Go before the delay" "$out" "order=50"
expect "both wait in Symfony's delay queue" "$(queue_count delay_to_go__8000_delay)" "2"
out=$(goapp messenger:consume to_go --limit=2 --time-limit=30) || fail "Go consume: $out"
at_least "the message of PHP reached Go after its delay" "$(elapsed "$out" 50 1)" 8000
at_least "the message of Go reached Go after its delay" "$(elapsed "$out" 51 1)" 8000
no_precondition

step "4. A message delayed by Go reaches PHP after its delay, not before"
goapp app:send receipt 60 --delay=8000 >/dev/null
# This time Go created the delay queue, and PHP declares it again.
php app:dispatch receipt 61 --delay=8000 >/dev/null || fail "PHP cannot use the delay queue of Go"
out=$(php messenger:consume from_go --time-limit=2) || fail "PHP consume: $out"
lacks "nothing reaches PHP before the delay" "$out" "order=60"
expect "both wait in Symfony's delay queue" "$(queue_count delay_from_go__8000_delay)" "2"
out=$(php messenger:consume from_go --limit=2 --time-limit=30) || fail "PHP consume: $out"
at_least "the message of Go reached PHP after its delay" "$(elapsed "$out" 60 1)" 8000
at_least "the message of PHP reached PHP after its delay" "$(elapsed "$out" 61 1)" 8000
no_precondition

step "5. Retries: Go retries what PHP sent, PHP retries what Go sent"
php app:dispatch order 43 >/dev/null
out=$(goapp messenger:consume to_go --limit=2 --time-limit=30) || fail "Go consume: $out"
contains "the first attempt failed" "$out" "GO received OrderPaid order=43 attempt=1"
at_least "Go retried it after its one-second delay" "$(elapsed "$out" 43 2)" 1000
contains "through the retry queue Symfony would use" "$(queue_names)" "delay_to_go_to_go_1000_retry"
goapp app:send receipt 77 >/dev/null
out=$(php messenger:consume from_go --limit=2 --time-limit=30) || fail "PHP consume: $out"
at_least "PHP retried the message of Go after its one-second delay" "$(elapsed "$out" 77 2)" 1000
expect "nothing is left in the queues" "$(queue_count to_go) $(queue_count from_go) $(queue_count failed)" "0 0 0"

step "6. A message whose class Go does not know is parked, readable by PHP"
php app:dispatch unknown kept-as-sent >/dev/null
goapp messenger:consume to_go --limit=1 --time-limit=30 >/dev/null 2>&1 || fail "Go consume"
expect "it left to_go for the failure queue" "$(queue_count to_go) $(queue_count failed)" "0 1"
out=$(php messenger:consume failed --limit=1 --time-limit=30) || fail "PHP consume: $out"
contains "PHP reads it from the failure queue, as it was sent" "$out" "PHP received NotForGo note=kept-as-sent"
expect "the failure queue is empty" "$(queue_count failed)" "0"

step "7. On a new broker, Symfony Go declares first; Symfony PHP uses it"
fresh_broker
expect "the broker is empty" "$(queue_names)" ""
goapp messenger:consume to_go --stop-when-empty >/dev/null || fail "Go consume"
goapp app:send receipt 80 >/dev/null
goapp app:send order 81 --delay=3000 >/dev/null
expect "Go declared the queues and the delay queue" "$(queue_names)" "delay_to_go__3000_delay from_go to_go"
php app:dispatch order 82 --delay=3000 >/dev/null || fail "PHP cannot use the topology of Go"
php messenger:setup-transports >/dev/null || fail "PHP cannot declare its topology over the one of Go"
out=$(php messenger:consume from_go --limit=1 --time-limit=30) || fail "PHP consume: $out"
contains "PHP received through the queue Go declared" "$out" "PHP received ReceiptSent order=80 attempt=1"
out=$(goapp messenger:consume to_go --limit=2 --time-limit=30) || fail "Go consume: $out"
at_least "the delayed message of Go came after its delay" "$(elapsed "$out" 81 1)" 3000
at_least "the delayed message of PHP came after its delay" "$(elapsed "$out" 82 1)" 3000
no_precondition

printf '\nSymfony PHP and Symfony Go interoperate through RabbitMQ.\n'
