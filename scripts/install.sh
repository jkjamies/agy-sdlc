#!/bin/sh
# install.sh installs agy-orchestrator and agy-worker from a release of the
# agy-sdlc repository. It downloads with gh, so your own GitHub sign-in is
# what reaches the private repository, and nothing is published anywhere:
#
#   sh install.sh           the newest release
#   sh install.sh v0.1.0    that release
#
# AGY_SDLC_REPO names the repository, jkjamies/agy-sdlc by default, and
# AGY_SDLC_BIN the folder to install into, ~/.local/bin by default. The
# download is checked against the release's SHA256SUMS before anything is
# installed. Running it again with a newer version upgrades.
set -eu

repo=${AGY_SDLC_REPO:-jkjamies/agy-sdlc}
bin=${AGY_SDLC_BIN:-$HOME/.local/bin}

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

[ "$#" -le 1 ] || fail "give at most one version, such as v0.1.0"
[ "$(uname -s)" = Darwin ] || fail "the releases are for macOS"
case "$(uname -m)" in
arm64 | aarch64) arch=arm64 ;;
x86_64 | amd64) arch=amd64 ;;
*) fail "no release is built for $(uname -m)" ;;
esac
command -v gh >/dev/null 2>&1 || fail "install gh, GitHub's CLI, and sign in to it with gh auth login"

version=${1:-}
if [ -z "$version" ]; then
	version=$(gh release view --repo "$repo" --json tagName --jq .tagName) ||
		fail "couldn't ask $repo for its newest release"
fi
# A release's name goes into file names, so it is held to a version's
# characters.
case "$version" in
v[0-9]*) ;;
*) fail "$version isn't a release, such as v0.1.0" ;;
esac
case "$version" in
*[!A-Za-z0-9._-]*) fail "$version isn't a release, such as v0.1.0" ;;
esac

tarball="agy-sdlc_${version}_darwin_${arch}.tar.gz"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/agy-sdlc-install.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
chmod 700 "$tmp"

gh release download "$version" --repo "$repo" --dir "$tmp" --pattern "$tarball" --pattern SHA256SUMS ||
	fail "couldn't download $tarball and SHA256SUMS from $repo's release $version"
[ -f "$tmp/$tarball" ] || fail "$repo's release $version has no $tarball"
[ -f "$tmp/SHA256SUMS" ] || fail "$repo's release $version has no SHA256SUMS"

# The one checksum line for this tarball, checked before anything is
# unpacked.
lines=$(awk -v f="$tarball" '$2 == f || $2 == "*" f' "$tmp/SHA256SUMS")
[ -n "$lines" ] || fail "SHA256SUMS lists no checksum for $tarball"
[ "$(printf '%s\n' "$lines" | wc -l | tr -d ' ')" = 1 ] || fail "SHA256SUMS lists $tarball more than once"
(cd "$tmp" && printf '%s\n' "$lines" | shasum -a 256 -c) >/dev/null 2>&1 ||
	fail "$tarball doesn't match its checksum in SHA256SUMS"

mkdir "$tmp/unpacked"
tar -xzf "$tmp/$tarball" -C "$tmp/unpacked" || fail "couldn't unpack $tarball"
for cmd in agy-orchestrator agy-worker; do
	if [ ! -f "$tmp/unpacked/$cmd" ] || [ -L "$tmp/unpacked/$cmd" ]; then
		fail "$tarball holds no $cmd"
	fi
done

mkdir -p "$bin"
for cmd in agy-orchestrator agy-worker; do
	# Through a temporary name and a rename, so an orchestrator running
	# now keeps the binary it started with.
	cp "$tmp/unpacked/$cmd" "$bin/.$cmd.new"
	chmod 755 "$bin/.$cmd.new"
	mv -f "$bin/.$cmd.new" "$bin/$cmd"
done

echo "Installed $version in $bin:"
"$bin/agy-orchestrator" version
"$bin/agy-worker" version
case ":$PATH:" in
*":$bin:"*) ;;
*) echo "$bin isn't on your PATH yet: add it, such as with: echo 'export PATH=\"$bin:\$PATH\"' >> ~/.zprofile" ;;
esac
