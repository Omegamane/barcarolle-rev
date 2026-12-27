# The desktop program

Everything runs from one executable, `barcarolle`: preparing the game files, the server, the admin page and the
APK patcher. It needs nothing else installed. `tools/build_desktop.sh` builds it for Linux
and Windows (`build/barcarolle`, `build/barcarolle.exe`) and the server for phones (`build/android/`, used by
`patch -standalone`).

Every build is static and records its commit (`go version -m build/barcarolle`). `tools/build_desktop.sh --release`
builds only from a clean checkout of a tagged commit. It writes to `build/release/<tag>/` with a `SHA256SUMS`;
publish the sums with the files. Builds are reproducible: the same tag built with the same Go version gives the same
sums (checked with Go 1.27.4), so anyone can rebuild a release and compare.

Started without arguments in a console (a double-click), it opens **the menu** (`barcarolle menu`), which runs
everything below for a player: it moves the files from `game-files/` into `raw/`, makes the
server's files from them (`barcarolle prepare`), patches the APK, offers to download Google's platform tools (HTTPS from dl.google.com, unpacked into
`platform-tools/`, only after asking), waits for a device, installs the app and copies the bundles. It works in
the folder that holds the bundle lists: a player package, or this repository (also when the program sits in `build/`).

**Player packages.** `tools/build_desktop.sh` also writes `barcarolle-<version>-windows.zip` and `-linux.zip`:
the program, the servers for phones, the bundle lists, the docs and an empty `game-files/`.
They hold no game files.

```
barcarolle menu                    the menu (what a double-click opens)
barcarolle [serve]                 start the server (the default when not started from a terminal)
barcarolle prepare                 make the server's files from the game's (the menu's step 1)
barcarolle setup -from-repo DIR    copy the game files from this repository into a data folder, then patch the APK
barcarolle patch [-root URL]       patch the APK again, e.g. for a phone (http://192.168.x.y:8080)
barcarolle patch -standalone       an APK with the server inside (a phone needs no PC); -translation DIR adds a built translation
barcarolle verify FILE.apk         check a patched APK
barcarolle admin                   open the admin page of the server inside the APK (phone on adb)
barcarolle push                    copy the game's bundles onto the phone (only those it lacks)
barcarolle data-apps               the game's bundles as data apps (APKs) for a phone with no network or cable
barcarolle translate               the translators' editor in the browser (docs/translation.md)
barcarolle serve -translated       start the server with the translation built in the editor
```

`serve` accepts connections from this PC only, unless you add `-lan`. Use `-lan` for a phone over Wi-Fi, or
when the program runs inside WSL and the emulator runs on Windows. With `-lan`, every device on your network can
reach the game server; the admin page always stays local. `serve` prints a note when the APK's address needs `-lan`.

It works on one **data folder**: `-data DIR`; else the folder named on the first line of `barcarolle-data.txt`
next to the program; else `barcarolle-data/` next to it; else the repository it is started from. A data folder
made by `setup` holds `master/`, `cache/` (about 5 GB), `bundle_deps.json`, `manifest/`, `rebuilt/`, `state/`
(accounts, copied once and never overwritten), `logs/`, `key/` (the signing key, so new APKs upgrade the
installed one), `apk/original.apk` and the patched APK. `config.json` remembers the address the APK was patched
for, which `serve` uses for the help pages. The editor adds `my-translation/` (your texts) and `translated/` (the files
made of them, `build/my-translation/` in a repository). **The data folder holds your game files: don't share it.**

On Windows with the repository inside WSL, nothing has to be copied: put `barcarolle.exe` in a Windows folder
and next to it a `barcarolle-data.txt` whose first line is the repository's Windows path (`wslpath -w .` prints
it, e.g. `\\wsl.localhost\Ubuntu\home\you\barcarolle-rev`). Double-clicking the program then starts the
server on that repository and opens the admin page. The Windows emulator reaches it as `10.0.2.2:8080`, without
`-lan`. Run
one server at a time: a server still running inside WSL holds port 8080.

[Back to the README](../README.md)
