#!/usr/bin/env bash
# Benchmark: Symfony Go against Symfony PHP on FrankenPHP (classic and
# worker mode). Everything runs in Docker on one machine: the server on its
# own CPU cores, the load generator (oha) on others, on a private network.
#
#   ./run.sh                 build the images, measure, write results/
#   ROUNDS=1 DURATION=3s ./run.sh     a quick pass
set -euo pipefail
cd "$(dirname "$0")"

ROUNDS=${ROUNDS:-3}                 # independent passes; the summary takes the median
DURATION=${DURATION:-6s}            # length of one measurement
WARMUP=${WARMUP:-3s}                # discarded load before each scenario
CONCURRENCY=${CONCURRENCY:-"1 64 256"}
SERVER_CPUS=${SERVER_CPUS:-0-3}     # cores of the server under test
LOAD_CPUS=${LOAD_CPUS:-8-15}        # cores of the load generator
NETWORK=sfgo-bench
SERVER=bench-server
OHA=ghcr.io/hatoo/oha:latest
RESULTS=results

TARGETS="go php-classic php-worker"
SCENARIOS="plaintext json template database validation"

log() { printf '\n== %s\n' "$*" >&2; }

build() {
    log "Building the images"
    docker build -q -t sfgo-bench-go -f goapp/Dockerfile .. >/dev/null
    docker build -q -t sfgo-bench-php -f symfony/Dockerfile . >/dev/null
    docker pull -q "$OHA" >/dev/null
    docker network create "$NETWORK" >/dev/null 2>&1 || true
}

start() { # target
    docker rm -f "$SERVER" >/dev/null 2>&1 || true
    case "$1" in
        go)          docker run -d --name "$SERVER" --network "$NETWORK" --cpuset-cpus="$SERVER_CPUS" sfgo-bench-go >/dev/null ;;
        php-classic) docker run -d --name "$SERVER" --network "$NETWORK" --cpuset-cpus="$SERVER_CPUS" sfgo-bench-php >/dev/null ;;
        php-worker)  docker run -d --name "$SERVER" --network "$NETWORK" --cpuset-cpus="$SERVER_CPUS" \
                         -e FRANKENPHP_CONFIG="worker ./public/index.php" sfgo-bench-php >/dev/null ;;
        *) echo "unknown target $1" >&2; exit 1 ;;
    esac
    # Wait until the application answers, or give up with its logs.
    for _ in $(seq 1 100); do
        probe=$(oha_run -n 1 -c 1 "http://$SERVER/plaintext" 2>/dev/null || true)
        case "$probe" in
            *'"200": 1'*) return 0 ;;
        esac
        sleep 0.2
    done
    echo "the target $1 did not start:" >&2
    docker logs "$SERVER" >&2 || true
    exit 1
}

oha_run() {
    docker run --rm --network "$NETWORK" --cpuset-cpus="$LOAD_CPUS" "$OHA" --no-tui --output-format json "$@"
}

load() { # scenario, then oha arguments
    local scenario=$1; shift
    case "$scenario" in
        plaintext)  oha_run "$@" "http://$SERVER/plaintext" ;;
        json)       oha_run "$@" "http://$SERVER/json" ;;
        template)   oha_run "$@" "http://$SERVER/hello/Fabien" ;;
        database)   oha_run "$@" "http://$SERVER/posts" ;;
        validation) oha_run "$@" -m POST -T application/json -d '{"title":"Hello","body":"World"}' "http://$SERVER/api/validate" ;;
    esac
}

memory() { docker stats --no-stream --format '{{.MemUsage}}' "$SERVER" | cut -d/ -f1 | tr -d ' '; }

build
rm -rf "$RESULTS"
mkdir -p "$RESULTS/raw"

{
    echo "date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "rounds=$ROUNDS duration=$DURATION warmup=$WARMUP concurrency=$CONCURRENCY"
    echo "server_cpus=$SERVER_CPUS load_cpus=$LOAD_CPUS"
    echo "host=$(uname -srm)"
    echo "docker=$(docker info --format '{{.ServerVersion}} {{.OperatingSystem}} cpus={{.NCPU}} mem={{.MemTotal}}')"
    echo "go=$(docker run --rm golang:1.27 go version)"
    echo "php=$(docker run --rm --entrypoint php sfgo-bench-php -v | head -1)"
    echo "frankenphp=$(docker run --rm --entrypoint frankenphp sfgo-bench-php version | head -1 | cut -d' ' -f1-2)"
    echo "symfony=$(docker run --rm --entrypoint php sfgo-bench-php bin/console --version)"
    echo "oha=$(docker run --rm "$OHA" --version)"
    echo "image_go_bytes=$(docker image inspect --format '{{.Size}}' sfgo-bench-go)"
    echo "image_php_bytes=$(docker image inspect --format '{{.Size}}' sfgo-bench-php)"
} > "$RESULTS/environment.txt"

for round in $(seq 1 "$ROUNDS"); do
    for target in $TARGETS; do
        log "Round $round/$ROUNDS: $target"
        start "$target"
        echo "$target $round idle $(memory)" >> "$RESULTS/memory.txt"
        for scenario in $SCENARIOS; do
            load "$scenario" -z "$WARMUP" -c 64 >/dev/null
            for c in $CONCURRENCY; do
                load "$scenario" -z "$DURATION" -c "$c" > "$RESULTS/raw/${target}__${scenario}__c${c}__r${round}.json"
            done
        done
        echo "$target $round loaded $(memory)" >> "$RESULTS/memory.txt"
        docker rm -f "$SERVER" >/dev/null
    done
done

log "Measuring cold starts"
python3 coldstart.py > "$RESULTS/coldstart.txt"

log "Summary"
python3 summarize.py "$RESULTS" | tee "$RESULTS/summary.md"
