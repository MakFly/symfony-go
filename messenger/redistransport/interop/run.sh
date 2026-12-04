#!/usr/bin/env bash
# Checks that Symfony Go's Redis transport is wire-compatible with Symfony's
# (symfony/redis-messenger), against a real Symfony application built from
# the official skeleton:
#
#   1. Symfony PHP dispatches, Symfony Go consumes
#   2. Symfony Go dispatches, Symfony PHP consumes
#   3. a delayed message, each way, is received only once due
#   4. a PHP worker and a Go worker in one consumer group share a batch,
#      each message handled exactly once
#   5. a message whose class Go does not know is parked in the failure
#      stream with its original content, and PHP handles it from there
#
# It needs Docker; the first run downloads and builds the images.
#
#   ./run.sh          run and tear down
#   KEEP=1 ./run.sh   leave the containers up to look around
set -euo pipefail
cd "$(dirname "$0")"

# SYMFONY=7.4 builds the PHP application on that version of Symfony instead
# of the latest stable one.
SYMFONY=${SYMFONY:-}
export SYMFONY_CONSTRAINT=${SYMFONY:+$SYMFONY.*}

compose() { docker compose --progress quiet --profile tools "$@"; }
php() { compose run --rm -T php "$@"; }
goapp() { compose run --rm -T go "$@"; }
redis() { compose exec -T redis redis-cli --raw "$@"; }
step() { printf '\n== %s\n' "$*"; }
fail() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }
expect() { # description, actual, expected
    [ "$2" = "$3" ] || fail "$1: got \"$2\", expected \"$3\""
    printf '  ok    %s\n' "$1"
}
expect_match() { # description, actual, extended regexp
    grep -Eq -- "$3" <<<"$2" || fail "$1: \"$2\" does not match /$3/"
    printf '  ok    %s\n' "$1"
}
expect_no_match() { # description, actual, extended regexp
    if grep -Eq -- "$3" <<<"$2"; then fail "$1: \"$2\" matches /$3/"; fi
    printf '  ok    %s\n' "$1"
}
now_ms() { redis TIME | { read -r s; read -r us; echo $((s * 1000 + us / 1000)); }; }
# The value of the "message" field of the only entry of a stream.
only_message() { redis XRANGE "$1" - + | sed -n 3p; }
pending() { redis XPENDING "$1" symfony | head -1; }

logs=$(mktemp -d)
cleanup() {
    rm -rf "$logs"
    if [ -z "${KEEP:-}" ]; then
        compose down --volumes --remove-orphans >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT

step "Building and starting"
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
compose up -d --wait redis >/dev/null

# What Symfony stores: one field, "message", the PHP serialization (phpredis'
# default serializer) of the JSON body+headers of the Symfony serializer.
entry_shape='^s:[0-9]+:"\{"body":"\{.*\}","headers":\{.*"type":"App\\\\Message\\\\[A-Za-z]+".*\}\}";$'

step "1. Symfony PHP dispatches OrderPaid, Symfony Go consumes it"
php app:send order 42
message=$(only_message go)
printf '  entry written by PHP: %s\n' "$message"
expect_match "PHP's entry has Symfony's shape" "$message" "$entry_shape"
out=$(goapp messenger:consume go --stop-when-empty)
expect_match "the Go handler got the order" "$out" '^HANDLED go OrderPaid 42 customer42@example.com '
expect "the entry was acknowledged and deleted" "$(redis XLEN go) $(pending go)" "0 0"

step "2. Symfony Go dispatches ReceiptSent, Symfony PHP consumes it"
message=$(only_message php)
printf '  entry written by Go:  %s\n' "$message"
expect_match "Go's entry has Symfony's shape" "$message" "$entry_shape"
length=$(printf '%s' "$message" | sed -E 's/^s:([0-9]+):.*/\1/')
inner=$(printf '%s' "$message" | sed -E 's/^s:[0-9]+:"(.*)";$/\1/')
expect "the serialized length is the byte length" "$length" "$(printf '%s' "$inner" | LC_ALL=C wc -c | tr -d ' ')"
out=$(php messenger:consume php --limit=1 --time-limit=30)
expect_match "the PHP handler got the receipt" "$out" '^HANDLED php ReceiptSent 42 rcpt_42 '
expect "the entry was acknowledged and deleted" "$(redis XLEN php) $(pending php)" "0 0"

step "3a. A delayed message from Symfony PHP reaches Symfony Go once due"
php app:send order 43 --delay=8000
due=$(redis ZRANGE go__queue 0 -1 WITHSCORES | sed -n 2p)
expect "it waits in the sorted set go__queue, not in the stream" "$(redis ZCARD go__queue) $(redis XLEN go)" "1 0"
out=$(goapp messenger:consume go --stop-when-empty)
[ "$(now_ms)" -lt "$due" ] || fail "the check ran after the due date: the machine is too slow for an 8 s delay"
expect_no_match "Go does not receive it before it is due" "$out" 'OrderPaid 43'
while [ "$(now_ms)" -lt "$due" ]; do sleep 0.5; done
out=$(goapp messenger:consume go --stop-when-empty)
expect_match "Go receives it once due" "$out" '^HANDLED go OrderPaid 43 '
handled_at=$(printf '%s' "$out" | sed -nE 's/^HANDLED go OrderPaid 43 [^ ]+ ([0-9]+)$/\1/p')
[ "$handled_at" -ge "$due" ] || fail "handled at $handled_at, before its due date $due"
printf '  ok    handled %d ms after its due date\n' $((handled_at - due))
expect "nothing is left" "$(redis ZCARD go__queue) $(redis XLEN go)" "0 0"
# The receipt Go sent back while handling it is for PHP: drain it.
php messenger:consume php --limit=1 --time-limit=30 >/dev/null

step "3b. A delayed message from Symfony Go reaches Symfony PHP once due"
goapp app:send receipt 44 --delay=8000
due=$(redis ZRANGE php__queue 0 -1 WITHSCORES | sed -n 2p)
member=$(redis ZRANGE php__queue 0 -1)
printf '  member written by Go: %s\n' "$member"
expect_match "Go's member has Symfony's shape" "$member" '^\{"body":"\{.*\}","headers":\{.*\},"uniqid":"[A-Za-z0-9+/]{12}"\}$'
out=$(php messenger:consume php --time-limit=2)
[ "$(now_ms)" -lt "$due" ] || fail "the check ran after the due date: the machine is too slow for an 8 s delay"
expect_no_match "PHP does not receive it before it is due" "$out" 'ReceiptSent 44'
while [ "$(now_ms)" -lt "$due" ]; do sleep 0.5; done
out=$(php messenger:consume php --limit=1 --time-limit=30)
expect_match "PHP receives it once due" "$out" '^HANDLED php ReceiptSent 44 rcpt_44 '
handled_at=$(printf '%s' "$out" | sed -nE 's/^HANDLED php ReceiptSent 44 rcpt_44 ([0-9]+)$/\1/p')
[ "$handled_at" -ge "$due" ] || fail "handled at $handled_at, before its due date $due"
printf '  ok    handled %d ms after its due date\n' $((handled_at - due))
expect "nothing is left" "$(redis ZCARD php__queue) $(redis XLEN php)" "0 0"

step "4. A PHP worker and a Go worker share one consumer group"
php messenger:consume shared --time-limit=25 > "$logs/php.log" 2>&1 &
php_worker=$!
goapp messenger:consume shared --time-limit=25 > "$logs/go.log" 2>&1 &
go_worker=$!
for _ in $(seq 60); do
    consumers=$(redis XINFO CONSUMERS shared symfony 2>/dev/null | grep -Ec '^(php-1|go-1)$' || true)
    [ "$consumers" = 2 ] && break
    sleep 0.5
done
expect "both workers joined the group symfony of the stream shared" "$consumers" "2"
php app:send job 1 40 >/dev/null
goapp app:send job 41 80 >/dev/null
wait "$php_worker" || fail "the PHP worker failed: $(cat "$logs/php.log")"
wait "$go_worker" || fail "the Go worker failed: $(cat "$logs/go.log")"
handled=$(cat "$logs/php.log" "$logs/go.log" | sed -nE 's/^HANDLED (php|go) Job ([0-9]+)$/\2/p' | sort -n)
by_php=$(grep -c '^HANDLED php Job' "$logs/php.log" || true)
by_go=$(grep -c '^HANDLED go Job' "$logs/go.log" || true)
printf '  PHP handled %s, Go handled %s\n' "$by_php" "$by_go"
expect "the 80 jobs were handled exactly once each" "$(printf '%s\n' "$handled" | uniq | tr '\n' ' ')" "$(seq 1 80 | tr '\n' ' ')"
expect "no job was handled twice" "$(printf '%s\n' "$handled" | wc -l | tr -d ' ')" "80"
[ "$by_php" -gt 0 ] && [ "$by_go" -gt 0 ] || fail "one worker got nothing: the group was not shared"
printf '  ok    both workers took part\n'
expect "nothing is left nor pending" "$(redis XLEN shared) $(pending shared)" "0 0"

step "5. A message Go does not know is parked with its content, PHP handles it"
php app:send notforgo 7
goapp messenger:consume go --stop-when-empty >/dev/null 2>&1
expect "it left the stream go" "$(redis XLEN go) $(pending go)" "0 0"
message=$(only_message failed)
printf '  parked by Go:         %s\n' "$message"
expect_match "it is in the failure stream with its class and body" "$message" '^s:[0-9]+:"\{"body":"\{\\"id\\":7,\\"note\\":\\"only PHP reads this\\"\}","headers":\{.*"type":"App\\\\Message\\\\NotForGo"'
expect_match "with its origin, in Symfony's SentToFailureTransportStamp" "$message" '"X-Message-Stamp-Symfony\\\\Component\\\\Messenger\\\\Stamp\\\\SentToFailureTransportStamp":"\[\{\\"originalReceiverName\\":\\"go\\"\}\]"'
expect_match "with the reason" "$message" '"X-Symfony-Go-Decode-Error":"received from transport \\"go\\": .*no Go type is mapped'
out=$(php messenger:consume failed --limit=1 --time-limit=30)
expect_match "PHP handles it from the failure stream" "$out" '^HANDLED php NotForGo 7 only PHP reads this$'
expect "nothing is left" "$(redis XLEN failed) $(pending failed)" "0 0"

printf '\nThe Redis interoperability check passed.\n'
