#!/bin/sh
# Run the pinned golangci-lint for make lint and make format (#87).
# Usage: scripts/golangci-lint.sh lint|format
#
# The binary lives in .bin/ (ignored by Git) with the version in its name: it is downloaded once,
# checked against the SHA-256 below, and a new version installs itself. CI uses this same script.
# To change the version, copy the four checksums from golangci-lint-<version>-checksums.txt in the
# official GitHub release. The release must be built with the Go version of go.mod or a newer one.
set -eu

version=2.16.0
checksum() {
	case "$1" in
	darwin-amd64) echo 7710ab59de86192b35ec8426689c2f872a76ee4bd9bb32d1b5250a46bcdbe073 ;;
	darwin-arm64) echo 8f3104e0d219eab74e020263cc3b7a19f5b8868bbf4778ccce2eaaa86bfe5bcf ;;
	linux-amd64) echo 9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758 ;;
	linux-arm64) echo 528fd13315d32c624407cbd1f8e0193cbb469c3911ff5c998fbc5a40091e1066 ;;
	*) echo "golangci-lint: no pinned checksum for $1" >&2; return 1 ;;
	esac
}

cd "$(dirname "$0")/.."
bin=".bin/golangci-lint-$version"

# install downloads into a temporary folder and publishes the binary only after the checksum matches.
install() {
	os=$(uname -s | tr '[:upper:]' '[:lower:]')
	arch=$(uname -m)
	case "$arch" in
	x86_64) arch=amd64 ;;
	aarch64) arch=arm64 ;;
	esac
	expected=$(checksum "$os-$arch")
	name="golangci-lint-$version-$os-$arch"
	mkdir -p .bin
	tmp=$(mktemp -d .bin/lint-install.XXXXXX)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM
	echo "Installing golangci-lint $version in .bin/" >&2
	curl --fail --silent --show-error --location --retry 3 --output "$tmp/archive.tar.gz" \
		"https://github.com/golangci/golangci-lint/releases/download/v$version/$name.tar.gz"
	if command -v sha256sum >/dev/null 2>&1; then
		actual=$(sha256sum "$tmp/archive.tar.gz")
	else
		actual=$(shasum -a 256 "$tmp/archive.tar.gz")
	fi
	if [ "${actual%% *}" != "$expected" ]; then
		echo "golangci-lint: checksum mismatch for $name (expected $expected, got ${actual%% *})" >&2
		exit 1
	fi
	tar -xzf "$tmp/archive.tar.gz" -C "$tmp" "$name/golangci-lint"
	mv "$tmp/$name/golangci-lint" "$bin"
	rm -rf "$tmp"
	trap - EXIT HUP INT TERM
}

# go_files lists the Go files Git tracks or would add, so ignored folders are never read.
# scripts/experiments/images031 is a separate module with its own dependencies.
go_files() {
	git ls-files --cached --others --exclude-standard -- '*.go' ':!scripts/experiments/images031' |
		while IFS= read -r file; do [ ! -f "$file" ] || printf './%s\n' "$file"; done
}

[ -x "$bin" ] || install

case "${1:-}" in
lint) go_files | sed 's|/[^/]*$||' | sort -u | tr '\n' '\0' | xargs -0 "$bin" run ;;
format) go_files | tr '\n' '\0' | xargs -0 "$bin" fmt ;;
*) echo "usage: $0 lint|format" >&2; exit 2 ;;
esac
