#!/bin/sh
# Builds the desktop program (Linux, Windows) and the server for Android (static Linux builds that
# "barcarolle patch -standalone" puts inside the APK). Output in build/.
set -e
cd "$(dirname "$0")/.."
flags="-trimpath -ldflags=-s -ldflags=-w"
go build $flags -o build/barcarolle ./cmd/barcarolle
GOOS=windows GOARCH=amd64 go build $flags -o build/barcarolle.exe ./cmd/barcarolle
mkdir -p build/android
for arch in arm64 arm amd64; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOARM=7 go build $flags -o build/android/barcarolle-linux-$arch ./cmd/barcarolle
done
ls -l build/barcarolle build/barcarolle.exe build/android/
