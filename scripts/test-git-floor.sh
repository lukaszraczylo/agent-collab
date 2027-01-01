#!/usr/bin/env bash
# Runs the test suite against the oldest supported git, inside a container.
# Usage: scripts/test-git-floor.sh [image]   (default alpine:3.19, which carries git 2.43)
set -euo pipefail

image="${1:-alpine:3.19}"
root="$(cd "$(dirname "$0")/.." && pwd)"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT

arch="$(docker info --format '{{.Architecture}}')"
case "$arch" in
aarch64 | arm64) goarch=arm64 ;;
x86_64 | amd64) goarch=amd64 ;;
*)
	echo "unsupported container architecture: $arch" >&2
	exit 1
	;;
esac

cd "$root"
for dir in internal/*/; do
	pkg="$(basename "$dir")"
	# A package without tests produces no binary.
	GOOS=linux GOARCH="$goarch" CGO_ENABLED=0 go test -c -o "$out/$pkg.test" "./internal/$pkg"
done

# The tests run as a normal user: root would pass permission checks that must fail.
docker run --rm -v "$out":/bins:ro -v "$root":/src:ro "$image" sh -c '
	apk add --no-cache git openssh-keygen >/dev/null
	git --version
	adduser -D tester >/dev/null
	failed=0
	for bin in /bins/*.test; do
		name=$(basename "$bin" .test)
		work=/tmp/work/$name
		mkdir -p "$work" && chown tester "$work"
		# Tests read repository files by path from their package directory.
		# The exit keeps the shell as the parent: tests use their parent as a process that can be ended, and process 1 cannot.
		if su tester -c "cd /src/internal/$name && HOME=$work $bin -test.count=1; exit \$?" >"$work.log" 2>&1; then
			echo "ok   $name"
		else
			echo "FAIL $name"
			grep -E "^--- FAIL|Error:" "$work.log" | head -10
			failed=1
		fi
	done
	exit $failed
'
