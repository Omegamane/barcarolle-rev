#!/bin/sh
# Builds the desktop program (Linux, Windows) and the server for Android (static Linux builds that
# "barcarolle patch -standalone" puts inside the APK). Output in build/.
#
#   tools/build_desktop.sh            development build
#   tools/build_desktop.sh --release  release build: only from a clean checkout of a tagged commit, into
#                                     build/release/<tag>/ with SHA256SUMS (publish the sums with the files,
#                                     so players can check what they download)
#
# Every binary is static (CGO_ENABLED=0) and records its commit (go version -m <file> shows it).
set -e
cd "$(dirname "$0")/.."
out=build
if [ "$1" = "--release" ]; then
	if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
		echo "release: the checkout has uncommitted changes; commit or stash them first" >&2
		exit 1
	fi
	tag=$(git describe --exact-match --tags HEAD 2>/dev/null) || {
		echo "release: HEAD is not tagged; tag it first (git tag vX.Y.Z)" >&2
		exit 1
	}
	out=build/release/$tag
	rm -rf "$out"
fi
export CGO_ENABLED=0
flags="-trimpath -ldflags=-s -ldflags=-w"
mkdir -p "$out/android"
go build $flags -o "$out/barcarolle" ./cmd/barcarolle
GOOS=windows GOARCH=amd64 go build $flags -o "$out/barcarolle.exe" ./cmd/barcarolle
for arch in arm64 arm amd64; do
	GOOS=linux GOARCH=$arch GOARM=7 go build $flags -o "$out/android/barcarolle-linux-$arch" ./cmd/barcarolle
done
if [ -n "$tag" ]; then
	(cd "$out" && sha256sum barcarolle barcarolle.exe android/* > SHA256SUMS)
	echo "release $tag in $out ($(go version | cut -d' ' -f3)):"
	cat "$out/SHA256SUMS"
else
	ls -l "$out/barcarolle" "$out/barcarolle.exe" "$out/android/"
fi
