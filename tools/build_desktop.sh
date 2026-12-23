#!/bin/sh
# Builds the desktop program (Linux, Windows) and the server for Android (static Linux builds that
# "barcarolle patch -standalone" puts inside the APK). Output in build/.
#
#   tools/build_desktop.sh            development build
#   tools/build_desktop.sh --release  release build: only from a clean checkout of a tagged commit, into
#                                     build/release/<tag>/ with SHA256SUMS (publish the sums with the files,
#                                     so players can check what they download)
#
# Both also write the player packages, barcarolle-<version>-windows.zip and -linux.zip: the program, the
# servers for phones, the Python tools the menu's "prepare" runs, the bundle lists, the docs and an empty
# game-files/ folder. They hold no game files. The zips are reproducible (fixed order and times).
#
# Every binary is static (CGO_ENABLED=0) and records its commit (go version -m <file> shows it).
set -e
cd "$(dirname "$0")/.."
out=build
[ -x .tools/go/bin/go ] && PATH="$PWD/.tools/go/bin:$PATH" # a newer Go kept with the project
# Go releases with known holes in the packages we use (govulncheck) don't make a release.
mingo=1.27.5
if [ "$1" = "--release" ]; then
	gov=$(go env GOVERSION | sed 's/^go//; s/[ -].*//')
	if [ "$(printf '%s\n%s\n' "$mingo" "$gov" | sort -V | head -1)" != "$mingo" ]; then
		echo "release: Go $gov is too old; use $mingo or later (or unpack it as .tools/go)" >&2
		exit 1
	fi
fi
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
version=${tag:-dev}
python3 - "$out" "$version" "$(git log -1 --format=%ct)" <<'PY'
import os, sys, time, zipfile
out, version, ct = sys.argv[1], sys.argv[2], int(sys.argv[3])
when = time.gmtime(max(ct, 315532800))[:6]  # zip times start in 1980
readme = open("cmd/barcarolle/menu.go", encoding="utf-8").read().split("const gameFilesReadme = `")[1].split("`")[0]
common = [("android/" + n, os.path.join(out, "android", n), 0o644) for n in sorted(os.listdir(os.path.join(out, "android")))]
common += [(f"tools/{n}.py", f"tools/{n}.py", 0o644) for n in
           ("apicodec", "asset_inventory", "bundle_deps", "evsc", "make_manifest", "rebuild_ui")]
common += [(p, p, 0o644) for p in ("notes/asset_inventory.json", "notes/bundle_deps.json", "README.md", "LICENSE")]
common += [("docs/" + n, "docs/" + n, 0o644) for n in sorted(os.listdir("docs"))]
for osname, exe in (("windows", "barcarolle.exe"), ("linux", "barcarolle")):
    name = f"barcarolle-{version}-{osname}"
    files = [(exe, os.path.join(out, exe), 0o755)] + common
    with zipfile.ZipFile(os.path.join(out, name + ".zip"), "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
        def add(arc, data, mode):
            zi = zipfile.ZipInfo(f"barcarolle/{arc}", when)  # short: Windows paths stop at 260 characters
            zi.external_attr = (0o100000 | mode) << 16
            zi.compress_type = zipfile.ZIP_DEFLATED
            z.writestr(zi, data)
        for arc, src, mode in sorted(files):
            add(arc, open(src, "rb").read(), mode)
        nl = "\r\n" if osname == "windows" else "\n"
        add("game-files/README.txt", readme.replace("\n", nl).encode(), 0o644)
    print("package:", os.path.join(out, name + ".zip"), os.path.getsize(os.path.join(out, name + ".zip")) // 1024, "KiB")
PY
if [ -n "$tag" ]; then
	(cd "$out" && sha256sum barcarolle barcarolle.exe android/* barcarolle-*.zip > SHA256SUMS)
	echo "release $tag in $out ($(go version | cut -d' ' -f3)):"
	cat "$out/SHA256SUMS"
else
	ls -l "$out/barcarolle" "$out/barcarolle.exe" "$out/android/"
fi
