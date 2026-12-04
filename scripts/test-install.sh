#!/usr/bin/env bash
# Checks install.sh against a fake release served on localhost: the command
# is built for this machine, packaged the way GoReleaser packages it, and
# installed by the script — including the cases where it must refuse.
set -euo pipefail
cd "$(dirname "$0")/.."

version=v0.99.0
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac
asset="symfony-go_${os}_${arch}.tar.gz"

tmp=$(mktemp -d)
server=""
cleanup() {
    if [ -n "$server" ]; then
        kill "$server" 2>/dev/null || true
        wait "$server" 2>/dev/null || true
    fi
    rm -rf "$tmp"
}
trap cleanup EXIT

sum() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

pass() { printf '  ok    %s\n' "$1"; }
fail() { printf '  FAIL  %s\n' "$1" >&2; exit 1; }

# A release, as install.sh expects to find it on GitHub.
mkdir -p "$tmp/build" "$tmp/www/releases/download/$version" "$tmp/www/releases/latest/download"
CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/MakFly/symfony-go/framework.version=$version" -o "$tmp/build/symfony-go" ./cmd/symfony-go
cp LICENSE README.md "$tmp/build/"
tar -czf "$tmp/www/releases/download/$version/$asset" -C "$tmp/build" symfony-go LICENSE README.md
printf '%s  %s\n' "$(sum "$tmp/www/releases/download/$version/$asset")" "$asset" > "$tmp/www/releases/download/$version/checksums.txt"
cp "$tmp/www/releases/download/$version/"* "$tmp/www/releases/latest/download/"

port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$tmp/www" >/dev/null 2>&1 &
server=$!
for _ in $(seq 1 50); do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/releases/latest/download/checksums.txt" 2>/dev/null && break
    sleep 0.1
done

# install NAME VERSION: runs install.sh into its own directory.
install() {
    local dir="$tmp/install-$1"
    SYMFONY_GO_BASE_URL="http://127.0.0.1:$port/releases" SYMFONY_GO_VERSION="$2" SYMFONY_GO_INSTALL_DIR="$dir" \
        sh install.sh > "$tmp/$1.log" 2>&1
}

echo "install.sh:"

install pinned "$version" || { cat "$tmp/pinned.log"; fail "a pinned version installs"; }
reported=$("$tmp/install-pinned/symfony-go" --version)
case "$reported" in *"$version"*) ;; *) fail "the installed command reports $version" ;; esac
[ -x "$tmp/install-pinned/symfony-go" ] || fail "the command is executable"
pass "a pinned version installs and reports $version"

install latest latest || { cat "$tmp/latest.log"; fail "the latest version installs"; }
pass "the latest version installs"

install pinned "$version" || fail "installing over an existing command"
[ ! -e "$tmp/install-pinned/.symfony-go.new" ] || fail "no temporary file is left behind"
pass "installing again replaces the command cleanly"

# From here on the script must refuse, and install nothing.
refuses() { # name version description expected-message
    if install "$1" "$2"; then
        cat "$tmp/$1.log"
        fail "$3: the script must fail"
    fi
    [ ! -e "$tmp/install-$1/symfony-go" ] || fail "$3: nothing must be installed"
    grep -q "$4" "$tmp/$1.log" || { cat "$tmp/$1.log"; fail "$3: the error must say \"$4\""; }
    pass "$3 is refused"
}

refuses traversal "../../etc" "a version that is not a version" "invalid version"
refuses slash "v1/../../x" "a version with a path in it" "invalid version"
refuses missing "v9.9.9" "a release that does not exist" "cannot download"

printf 'tampered' >> "$tmp/www/releases/download/$version/$asset"
refuses tampered "$version" "an archive that does not match its checksum" "checksum mismatch"

printf 'abc  another-file.tar.gz\n' > "$tmp/www/releases/download/$version/checksums.txt"
refuses unlisted "$version" "an archive missing from the checksums" "no checksum published"

echo "install.sh: all checks passed"
