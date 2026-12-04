#!/bin/sh
# Installs the symfony-go command from a GitHub Release.
#
#   curl -fsSL https://raw.githubusercontent.com/MakFly/symfony-go/main/install.sh | sh
#
# Environment variables:
#   SYMFONY_GO_VERSION      version to install, e.g. v0.1.0 (default: the latest release)
#   SYMFONY_GO_INSTALL_DIR  where to put the command (default: ~/.local/bin)
#   SYMFONY_GO_BASE_URL     where the releases are served from (default: GitHub; for mirrors and tests)
#
# The archive is checked against the SHA-256 checksums published with the
# release before anything is installed.
set -eu

REPO="MakFly/symfony-go"

fail() {
    printf 'install.sh: %s\n' "$*" >&2
    exit 1
}

have() {
    command -v "$1" >/dev/null 2>&1
}

# download URL FILE
download() {
    # Plain HTTP is only accepted from an explicitly given base URL.
    case "$1" in
        https://*) secure="--proto =https --tlsv1.2" ;;
        *) secure="" ;;
    esac
    if have curl; then
        # shellcheck disable=SC2086 # $secure holds several options
        curl $secure -fsSL --retry 3 -o "$2" "$1" || fail "cannot download $1"
    elif have wget; then
        wget -q -O "$2" "$1" || fail "cannot download $1"
    else
        fail "curl or wget is required"
    fi
}

sha256() {
    if have sha256sum; then
        sha256sum "$1" | cut -d' ' -f1
    elif have shasum; then
        shasum -a 256 "$1" | cut -d' ' -f1
    else
        fail "sha256sum or shasum is required to verify the download"
    fi
}

# Everything runs from main, called on the last line: a download cut short
# cannot execute half of this script.
main() {
    version="${SYMFONY_GO_VERSION:-latest}"
    install_dir="${SYMFONY_GO_INSTALL_DIR:-$HOME/.local/bin}"
    base_url="${SYMFONY_GO_BASE_URL:-https://github.com/$REPO/releases}"

    case "$(uname -s)" in
        Linux) os=linux ;;
        Darwin) os=darwin ;;
        *) fail "unsupported system $(uname -s): on Windows, download the .zip from https://github.com/$REPO/releases or run: go install github.com/$REPO/cmd/symfony-go@latest" ;;
    esac
    case "$(uname -m)" in
        x86_64 | amd64) arch=amd64 ;;
        arm64 | aarch64) arch=arm64 ;;
        *) fail "unsupported architecture $(uname -m)" ;;
    esac

    if [ "$version" = latest ]; then
        url="$base_url/latest/download"
    else
        case "$version" in
            v[0-9]*) ;;
            *) fail "invalid version \"$version\": expected something like v0.1.0" ;;
        esac
        case "$version" in
            */* | *..*) fail "invalid version \"$version\"" ;;
        esac
        url="$base_url/download/$version"
    fi

    have tar || fail "tar is required"
    asset="symfony-go_${os}_${arch}.tar.gz"
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 130' INT TERM

    printf 'Downloading symfony-go (%s, %s/%s)...\n' "$version" "$os" "$arch"
    download "$url/$asset" "$tmp/$asset"
    download "$url/checksums.txt" "$tmp/checksums.txt"

    expected=$(awk -v file="$asset" '$2 == file { print $1 }' "$tmp/checksums.txt")
    [ -n "$expected" ] || fail "no checksum published for $asset"
    actual=$(sha256 "$tmp/$asset")
    [ "$expected" = "$actual" ] || fail "checksum mismatch for $asset: expected $expected, got $actual. Nothing was installed."

    tar -xzf "$tmp/$asset" -C "$tmp" symfony-go || fail "cannot extract $asset"
    mkdir -p "$install_dir" || fail "cannot create $install_dir"
    # Copy next to the target, then rename: an existing command is replaced
    # in one step, never left half written.
    cp "$tmp/symfony-go" "$install_dir/.symfony-go.new" || fail "cannot write to $install_dir"
    chmod 755 "$install_dir/.symfony-go.new"
    mv -f "$install_dir/.symfony-go.new" "$install_dir/symfony-go" || fail "cannot install into $install_dir"

    installed=$("$install_dir/symfony-go" --version) || fail "the installed command does not run"
    printf 'Installed %s in %s\n' "$installed" "$install_dir"

    # shellcheck disable=SC2016 # $PATH must be printed, not expanded
    case ":$PATH:" in
        *":$install_dir:"*) ;;
        *) printf '\n%s is not in your PATH. Add it, for instance:\n  export PATH="%s:$PATH"\n' "$install_dir" "$install_dir" ;;
    esac
    if ! have go; then
        printf '\nGo is not installed: applications are built with Go 1.26 or later, see https://go.dev/dl/\n'
    fi
    printf '\nCreate an application with:\n  symfony-go new my-project\n'
}

main "$@"
