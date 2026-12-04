#!/usr/bin/env bash
# Rehearses a release without publishing anything.
#
# It commits the files a push would publish into a throw-away repository,
# tags it, and makes Go fetch github.com/MakFly/symfony-go from there. Then
# it does what a user does: install the command, create an application, test
# it. What it proves is that the published module is complete — that an
# application depending on a tag, with no access to this working copy, works.
set -euo pipefail
cd "$(dirname "$0")/.."

module=github.com/MakFly/symfony-go
version=v0.99.0

git rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
    echo "this script needs a git repository to know which files would be published (git init is enough)" >&2
    exit 1
}

tmp=$(mktemp -d)
cleanup() {
    # The module cache is read-only by design.
    chmod -R u+w "$tmp" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

step "Checking that git ignores no file of the skeleton"
ignored=$(git ls-files -o -i --exclude-standard -- skeleton/app | grep -v '^skeleton/app/var/' || true)
[ -z "$ignored" ] || fail "these files of the skeleton are ignored by git and would be missing from a release:
$ignored"
echo "none"

step "Committing the publishable files to a throw-away repository, tagged $version"
mkdir "$tmp/repo"
git ls-files -co --exclude-standard -z | tar --null -T - -cf - | tar -xf - -C "$tmp/repo"
# From here on git ignores the configuration of the user: no commit signing
# waiting for a passphrase, no hooks, no URL rewriting other than ours.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git -C "$tmp/repo" init -q -b main
git -C "$tmp/repo" add -A
git -C "$tmp/repo" -c user.name=e2e -c user.email=e2e@example.invalid -c commit.gpgsign=false commit -q --no-verify -m "release rehearsal"
git -C "$tmp/repo" -c tag.gpgsign=false tag "$version"
echo "$(git -C "$tmp/repo" ls-files | wc -l | tr -d ' ') files"

# Everything Go downloads from now on goes to a private module cache, so
# that the rehearsal version never pollutes the real one.
shared_cache=$(go env GOMODCACHE)
export GOMODCACHE="$tmp/modcache"
export GOFLAGS=-mod=mod GOWORK=off
export GONOPROXY="$module" GONOSUMDB="$module" GOPRIVATE="$module"
export GOPROXY="file://$shared_cache/cache/download,https://proxy.golang.org,direct"
# git, when asked for the GitHub URL of the module, reads the local repository.
export GIT_CONFIG_COUNT=2
export GIT_CONFIG_KEY_0="url.file://$tmp/repo.insteadOf" GIT_CONFIG_VALUE_0="https://$module"
export GIT_CONFIG_KEY_1="protocol.file.allow" GIT_CONFIG_VALUE_1="always"

step "go install $module/cmd/symfony-go@$version"
GOBIN="$tmp/gobin" go install "$module/cmd/symfony-go@$version"
installed=$("$tmp/gobin/symfony-go" --version)
echo "$installed"
case "$installed" in *"$version"*) ;; *) fail "the command installed with go install must report $version" ;; esac

step "The command as a release build"
(cd "$tmp/repo" && CGO_ENABLED=0 go build -trimpath -ldflags "-X $module/framework.version=$version" -o "$tmp/bin/symfony-go" ./cmd/symfony-go)
"$tmp/bin/symfony-go" --version

step "symfony-go new"
"$tmp/bin/symfony-go" new "$tmp/app"
cd "$tmp/app"
# `go mod tidy` has rewritten the file: the line is inside a require block.
grep -Eq "^(require)?[[:space:]]*$module $version\$" go.mod || { cat go.mod; fail "go.mod must require $module $version"; }
if grep -q "replace" go.mod; then cat go.mod; fail "go.mod must not point at a local directory"; fi
if grep -rq "$tmp/repo\|skeleton/app" --include='*.go' --include='go.mod' .; then fail "the application refers to the framework sources"; fi

step "The application builds, passes its tests and migrates"
go vet ./...
tests=$(go test -count=1 -v ./... 2>&1) || { echo "$tests"; fail "the tests of the generated application fail"; }
grep -q -- "--- PASS: TestBlog" <<<"$tests" || { echo "$tests"; fail "the tests of the application did not run"; }
if grep -q -- "--- SKIP" <<<"$tests"; then echo "$tests"; fail "tests were skipped"; fi
echo "$(grep -c -- '--- PASS' <<<"$tests") tests passed"
migrated=$(go run . migrations:migrate --no-interaction)
grep "Successfully executed" <<<"$migrated" || { echo "$migrated"; fail "migrations:migrate"; }
about=$(go run . about)
grep -q "$version" <<<"$about" || { echo "$about"; fail "the application must report the framework version $version"; }
echo "the application reports Symfony Go $version"

printf '\nRelease rehearsal passed.\n'
