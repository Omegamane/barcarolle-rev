# barcarolle-rev

A replacement game server, written in Go, for **Grisaia Barcarolle X**
(`jp.co.fanzagames.grisaia_barcarolle_x`), the DMM mobile game that closed in 2023. It lets the original
Android client (v1.23.0) run again against a server on your own machine, so the game and its story
stay playable.

> **This repository contains no game files.** No APK, no assets, no master data. To use it, you need
> your own copy of the client and the data a device downloaded while the game was live.
> It is meant for personal and preservation use. Running a server for a closed game is a legal grey
> area in many places. **Don't redistribute the game's assets, its data or a patched APK.**

## Status

The client gets from launch to the home screen and plays most of the game offline:

| Area | State |
|---|---|
| Boot, guest login, master data, asset bundle CDN | works |
| Story and battles, party, units, equipment, level break | works |
| Gacha, shop and exchanges, presents, login bonus, missions, profile | works |
| Cooking minigame, special quests, character stories, onmyo skills | works |
| Expedition, forging, tower | works |
| Boss quests, ranking events | works |
| Past events back on a replayed 50-week calendar | works |
| Box gacha | works |
| Raid events | works |
| Screens the device never downloaded (item list, name/comment/title/party-name dialogs, auto-edit, recipe sale, ranking rewards, transfer code screens, help) | rebuilt from cached parts by `tools/rebuild_ui.py` |
| Admin page: give items, unlock content, reset or delete accounts, open any past event | works |
| Account transfer codes, in-game data delete, account export/import (admin page) | works |
| Prologue with its two training battles for new accounts, menu entries for transfer codes and back to the title | works |
| The server inside the APK, so a phone plays without a PC (see "Playing on a phone") | works on an emulator; a real phone not tested yet |

Some things can't come back as they were:

- **The original server's rules are lost.** Anything the client doesn't compute itself (drop rolls, a few
  rewards and limits) is rebuilt from the master data plus judgement. Each source file's header says
  which rules come from the client and which are guesses.
- **Lost master tables.** The device cache never held the Mission and Gacha tables. Gacha is rebuilt from
  the cached banner art (the pull rates are the original ones; prices are guesses). Missions are new
  content that keeps the original numbering.
- **Some screens had to be rebuilt.** Thirteen UI bundles were never downloaded by the device the data came from.
  `tools/rebuild_ui.py` builds stand-ins from parts of cached screens (layouts are new, the art is the game's
  own). The help screen lists every topic, but its pages were on the closed official site, so each topic shows a
  placeholder page served by the server for now. The ExShop screen is rebuilt too, but this client version never shows a way to open it. The prologue's training battles
  lost their guide scripts and tap overlays; the stand-ins have new guide text, and the
  tutorial boss's entrance art is a recoloured copy of its sibling's. Some card and
  banner art was never cached at all and stays blank.
- **Real-money purchases** stay unreachable. Every gem pack's sale period has ended, and the payment
  endpoints refuse. Shop goods that were sold for paid gems cost the same number of free gems instead.

## What you need

- **The client APK, v1.23.0** (versionCode 1230000). v1.0.5 also patches, but the cached data is from the newer build.
- **The game's app data** from a device that played it: the `files/` folder of the app, specifically
  - `files/w.dgs.rel.mas/` (the encrypted master data cache)
  - `files/UnityCache/Shared/` (the asset bundle cache, about 5 GB)
- **Go 1.24+**, **Python 3.10+**, `openssl`.
- An **Android emulator** (an x86_64 AVD with ARM translation works) or an arm64 phone.

Python dependencies go in a local folder, and the tools run with `PYTHONPATH=.pydeps`:

```sh
pip install --target .pydeps UnityPy pycryptodome msgpack capstone pyelftools
```

## Playing on a phone

The server inside the APK lets a phone play with no PC running. The PC is needed only to set things up. This has
been tested on an x86_64 emulator so far, not yet on a real phone.

You need: the files from "What you need" above; an Android phone (Android 6 or later, arm64 or 32-bit ARM) with
about 6 GB free; a USB cable; and adb, from the Android SDK platform tools. Put their folder on the PATH, or unzip
it next to the `barcarolle` program as `platform-tools/`.

Once:

1. Do steps 1 and 2 of "Setup": the game files go in `raw/`, then the asset manifest and the rebuilt screens are
   generated. This is the only part that needs Python.
2. Build the program and the phone server: run `tools/build_desktop.sh` (Go 1.24+; on Windows, run it from WSL
   or Git Bash). It writes `build/barcarolle`, `build/barcarolle.exe` and `build/android/`.
3. From the repository root, patch the APK:

   ```sh
   build/barcarolle patch -standalone     # writes build/barcarolle-x-standalone.apk
   ```

   Any accounts in `state/` go into the APK as a starting point. Without them, or with `-no-accounts`, the phone
   starts with a new guest. Keep `build/debug-key/`: an APK signed with another key can't be installed over this one.
4. On the phone, turn on USB debugging (Settings → About phone → tap "Build number" seven times, then Developer
   options → USB debugging). Connect it and accept the prompt. `adb devices` should list it.
5. Install the APK, then start the game once, so the server can create its folder. Close it after about
   20 seconds; a black or empty screen is fine at this point.

   ```sh
   adb install -r build/barcarolle-x-standalone.apk
   ```

6. Copy the game's bundles onto the phone. The first copy takes 10–15 minutes:

   ```sh
   build/barcarolle push
   ```

7. Start the game. At this first start the server moves the bundles into the game's cache (about a minute).
   Then Unity checks its cache, which shows a black screen for up to a minute at every start. A new account
   begins with the prologue.

Afterwards:

- **Admin page:** connect the phone and run `build/barcarolle admin`. It opens the page in your browser.
- **Backups:** `adb pull /sdcard/Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/barcarolle/state`
  copies the accounts. The admin page can also export one account to a file.
- **Updating:** patch again and `adb install -r` the new APK. The game's data stays.
- **Don't uninstall the game.** Android deletes its `Android/data` folder along with it, including the accounts
  and the 5 GB of bundles. Back up `state/` first if you must.
- **A screen won't open:** a bundle is missing. Run `build/barcarolle push` again; it sends only what's missing.
  `server.log` in the folder above starts with a warning when the game's cache looks incomplete.
- **Keep the phone to yourself.** The APK and the phone's folder hold your copy of the game; don't share them.
  On Android 10 and older, read the warning under "Server inside the APK" below about apps with storage permission.

## Setup

1. **Put the game files in `raw/`** (git ignores this folder):

   ```
   raw/apk/new.apk                   the v1.23.0 APK
   raw/w.dgs.rel.mas/                from the app's files/ folder
   raw/UnityCache/Shared/            from the app's files/ folder
   ```

2. **Index the bundle cache and build the asset manifest.** The client loads an AssetBundleManifest
   first, and no device ever caches it, so it has to be generated. `notes/asset_inventory.json` and
   `notes/bundle_deps.json` are included; regenerate them if your cache differs (the second step takes a few minutes):

   ```sh
   PYTHONPATH=.pydeps python3 tools/asset_inventory.py raw/UnityCache/Shared notes/asset_inventory.json
   PYTHONPATH=.pydeps python3 tools/bundle_deps.py
   PYTHONPATH=.pydeps python3 tools/rebuild_ui.py         # never-cached screens and tutorial guides -> build/rebuilt/
   PYTHONPATH=.pydeps python3 tools/make_manifest.py      # writes build/assetbundles/DmmAndroid
   ```

   The rebuilt screens are made from your own cache and stay on your machine, like everything in `build/`.

3. **Patch the client** to talk to your server. For the emulator, the host is `10.0.2.2`; for a phone,
   use your PC's LAN address. The URL can be at most 34 bytes.

   ```sh
   PYTHONPATH=.pydeps python3 tools/patch_client.py --root http://10.0.2.2:8080
   ```

   This writes `build/barcarolle-x-patched.apk`, signed with a throwaway key kept in `build/debug-key/`
   (keep it so `adb install -r` can upgrade later). The patches force guest login, change the server
   URL, allow plain HTTP and skip the DMM SDK's online start-up. For v1.23.0 they also bring back the title
   screen's transfer button, send transfer codes over plain HTTP instead of the DMM SDK, add 引き継ぎコード (transfer code) and
   タイトルへ (back to the title) to the menu, and
   keep the prologue's two training battles, whose guide scripts and tap overlays were never cached: `tools/rebuild_ui.py`
   builds stand-ins (new guide text; `--skip-tutorial-battles` skips the battles instead). `notes/protocol.md` ("Client patches needed") lists them all.

4. **Run the server** from the repository root:

   ```sh
   go build -o build/server ./cmd/server && ./build/server
   ```

   It listens on IPv4 `0.0.0.0:8080`. Player data goes to `state/users.json` (delete it to start over) and
   request logs to `logs/`. Run `./build/server -h` for the flags.
   If the device reaches the server at another address than the emulator's `http://10.0.2.2:8080` (a phone on
   the LAN), pass that address as `-public-url`: the help screen's pages are linked under it.

   **Admin page:** open <http://127.0.0.1:8081/admin/> on the same computer (`-admin` changes the address; it
   must stay a loopback address, and `-admin ""` turns it off). It lists the accounts and can give items,
   stones, gold, units or event currency, unlock the main story, every event's stories in Memories, every unit
   or every title/icon/background, reset an account to a fresh start (the device stays signed in) or delete it (that device then needs
   `adb shell pm clear jp.co.fanzagames.grisaia_barcarolle_x`),
   and **open any past event now**: the replayed 2022–23 calendar moves by whole weeks so that event is on,
   with its shop and event gacha (saved in `state/calendar.json`; "Back to the normal rotation" undoes it).
   The game shows changes after a screen change; restarting the app always shows everything.
   **Saving and moving an account:** the admin page exports an account's game data to a JSON file and imports
   one onto whatever account a device is signed in as (keeping that login). To move to another device, issue a
   transfer code in the game (menu → 引き継ぎコード) or on the admin page ("Move to another device"); the password
   is 4–20 letters and digits. Then enter both on the new device's title screen (アカウント連携); the old device is
   then signed out. The title screen's delete-data button
   gives the device a new guest; the old account stays on the server (shown on the admin page, which can delete it).

5. **Install and start the game:** `adb install build/barcarolle-x-patched.apk`. A new guest account plays
   the prologue first, then starts with two units and some free stones (`-skip-tutorial` on the server skips the prologue).

### Desktop program

Once the steps above have produced the generated files (the asset manifest and the rebuilt screens), everything
else runs from one executable, `barcarolle`: the server, the admin page and the APK patcher (a Go port of
`tools/patch_client.py`, so it needs neither Python nor openssl). `tools/build_desktop.sh` builds it for Linux
and Windows (`build/barcarolle`, `build/barcarolle.exe`) and the server for phones (`build/android/`, used by
`patch -standalone`).

Every build is static and records its commit (`go version -m build/barcarolle`). `tools/build_desktop.sh --release`
builds only from a clean checkout of a tagged commit. It writes to `build/release/<tag>/` with a `SHA256SUMS`;
publish the sums with the files. Builds are reproducible: the same tag built with the same Go version gives the same
sums (checked with Go 1.27.4), so anyone can rebuild a release and compare.

```
barcarolle [serve]                 start the server (the default: double-clicking it does this)
barcarolle setup -from-repo DIR    copy the game files from this repository into a data folder, then patch the APK
barcarolle patch [-root URL]       patch the APK again, e.g. for a phone (http://192.168.x.y:8080)
barcarolle patch -standalone       an APK with the server inside (a phone needs no PC)
barcarolle verify FILE.apk         check a patched APK
barcarolle admin                   open the admin page of the server inside the APK (phone on adb)
barcarolle push                    copy the game's bundles onto the phone (only those it lacks)
```

`serve` accepts connections from this PC only, unless you add `-lan`. Use `-lan` for a phone over Wi-Fi, or
when the program runs inside WSL and the emulator runs on Windows. With `-lan`, every device on your network can
reach the game server; the admin page always stays local. `serve` prints a note when the APK's address needs `-lan`.

It works on one **data folder**: `-data DIR`; else the folder named on the first line of `barcarolle-data.txt`
next to the program; else `barcarolle-data/` next to it; else the repository it is started from. A data folder
made by `setup` holds `master/`, `cache/` (about 5 GB), `bundle_deps.json`, `manifest/`, `rebuilt/`, `state/`
(accounts, copied once and never overwritten), `logs/`, `key/` (the signing key, so new APKs upgrade the
installed one), `apk/original.apk` and the patched APK. `config.json` remembers the address the APK was patched
for, which `serve` uses for the help pages. **The data folder holds your game files: don't share it.**

On Windows with the repository inside WSL, nothing has to be copied: put `barcarolle.exe` in a Windows folder
and next to it a `barcarolle-data.txt` whose first line is the repository's Windows path (`wslpath -w .` prints
it, e.g. `\\wsl.localhost\Ubuntu\home\you\barcarolle-rev`). Double-clicking the program then starts the
server on that repository and opens the admin page. The Windows emulator reaches it as `10.0.2.2:8080`, without
`-lan`. Run
one server at a time: a server still running inside WSL holds port 8080.

### Server inside the APK (phones)

`barcarolle patch -standalone` writes `barcarolle-x-standalone.apk`: the server runs on the phone itself,
started with the game, and the game connects to `http://127.0.0.1:8080`. How it works:
- The server is packed as `lib/<abi>/libbarcarolle.so` (a static Linux build for arm64, 32-bit ARM and, for x86_64
  emulators, `libbarcarolle_x86_64.so`). Android unpacks it on install.
- A small `classes2.dex` (written by the patcher, no Android SDK needed) subclasses the game's `Application` and
  starts the server.
- The server's data (master data, manifest, rebuilt screens, help pages: 8 MB) is in `assets/barcarolle/`. Your
  accounts and event calendar also go in, but only as a starting point for a phone that has none (`-no-accounts`
  leaves them out).
- The server keeps its accounts and logs in `Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/barcarolle/`.
  `adb pull` copies them for a backup. On Android 10 and older, any app with storage permission can also read and
  change that folder, including the accounts, the login tokens and the admin key. `server.log` warns about it. Install
  only apps you trust on such a phone.
- The admin page needs a key, because any other app on the phone could reach its port. The server makes the key on
  its first start and keeps it in that folder, where only the game and adb can read it. To use the page, connect the
  phone with adb and run `barcarolle admin` on the PC: it forwards the page to `http://127.0.0.1:8091/admin/`
  (`-port`) and opens it with the key. The browser keeps the key in a cookie. Use `-adb PATH` when adb isn't on
  the PATH, and `-s SERIAL` when more than one device is connected.

The 5 GB of game bundles don't go in the APK. The game loads them from its Unity cache, and asks the server
only for the ones it lacks. adb can't write into that cache, because the game creates its folders without group
write access. So `barcarolle push` copies them into the server's folder instead. Install the APK, start the game
once (it makes its folders and the admin key), then, with the phone on adb:

```sh
adb install -r barcarolle-x-standalone.apk     # then start the game once and close it
barcarolle push                                # -adb PATH, -s SERIAL as for admin
```

`push` stops the game, compares the data folder's `cache/` with the bundles already on the phone and sends only
the missing ones (all of them the first time: 10–15 minutes over USB; `-all` sends everything again). Run it again
whenever you like: when the phone has every bundle, it says so and sends nothing.

On its next start, the server moves the bundles into the game's Unity cache, which takes no extra space. Until each
one has moved, the server sends it over HTTP. If the game's cache has fewer than about 17,000 bundles, `server.log`
starts with a warning, and screens whose bundles are missing won't open. Even an emulator that already played
against the desktop server needs this step: the game caches only the bundles it has opened.

With the full cache, the game shows a black screen for up to a minute at every start (about 60 s on an x86_64
emulator). Unity is checking its cache, and the original game did the same.

The APKs are signed with the same key, so installing one over the other keeps the game's data. Each patched APK also gets a new `buildDate` in
`boot.config`, derived from the server address. Without it, Unity would keep its extracted copy of the client
metadata, and with it the server address of the first patched APK the device ran.

### Emulator notes

- **Magenta UI:** v1.0.5 drew some screens magenta with Vulkan on, because the newer bundles' shaders have no
  Vulkan variant. v1.23.0 is built for OpenGL ES only, so it shouldn't happen any more. If it does, turn emulator
  Vulkan off (`Vulkan = off` in `~/.android/advancedFeatures.ini`, then cold boot).
- The emulator reaches the host only through IPv4 listeners, which is why the server binds `tcp4`.
- If bad master data ever got cached on the device, fix it on the server and clear the app's data
  (`adb shell pm clear jp.co.fanzagames.grisaia_barcarolle_x`). This also creates a new guest account.

## Layout

| Path | What |
|---|---|
| `cmd/server` | the server's entry point (repository layout, every flag) |
| `cmd/barcarolle` | the desktop program: server and APK patcher in one executable, one data folder; also the server inside the APK (`android` mode) |
| `internal/app` | starts the server from a set of paths (shared by both commands) |
| `internal/apkpatch` | the APK patcher and signer (v1 + v2), the Go port of `tools/patch_client.py` |
| `cmd/replay`, `internal/replay` | regression replays: recorded client traffic played back against the current server |
| `internal/apicodec` | the API wire format: MessagePack sealed with AES-256-CBC and a SHA-256 check |
| `internal/master` | serves the cached master data byte for byte, plus overrides for the newer-build data |
| `internal/server` | the endpoint handlers, one file per game area |
| `internal/store` | player data as a JSON file |
| `internal/gamedata` | generated tables embedded in the binary (schemas, rebuilt Gacha and Mission tables) |
| `tools/` | Python tools: the codec reference, APK patcher, master data decryption, asset extraction, generators |
| `notes/` | protocol notes, the API spec, content notes |

## Documentation

- `notes/protocol.md`: wire format, crypto, boot sequence, master data and asset delivery, client patches,
  and how each game area works (with the client methods it is based on).
- `notes/api_spec.md` / `.json`: request and response keys for every endpoint, generated by `tools/gen_api_spec.py`.
- `notes/content.md`: asset formats (story scripts, string tables, bundle categories) and extraction.

## Tests

```sh
go test ./...
```

The tests drive the server the way the client does (sealed requests over HTTP). Most of them need the
master data in `raw/w.dgs.rel.mas` and **skip** without it, so a clean checkout passes without testing much.

### Regression replays

The server logs every request it answers (`logs/server-<date>.jsonl`), and admin page actions too.
`cmd/replay` plays those logs back against the current code and compares the answers with a saved run:

```sh
go run ./cmd/replay -update     # save today's answers (build/replay/golden.jsonl.gz)
# ...change the server...
go run ./cmd/replay             # list the answers that changed; exit status 1 if any did
```

Each run starts from an empty player store, sets the clock to each request's recorded time and uses a
fixed-seed random source (drops, gacha, tokens), so the same logs and code always give the same answers.
Tokens, owner ids and transfer codes the server makes up are mapped from the recorded run to the replayed
one. `-summary` counts the answers whose error code differs from the log's: the logs don't hold hand
edits of `users.json` or admin actions from before they were logged (2026-12-08), and random rolls
differ from the recorded ones, so later requests can fail where they once worked. That's expected: the
check is between two replays. The logs and the golden file hold login tokens and player data, so
both stay out of git.

## Reverse-engineering tools

The `tools/` scripts that read the client (`il2dis.py`, `dis.sh`, `xref.sh`, `refresh_targets.py`,
`gen_api_spec.py`, `gen_server_tables.py`) expect an [Il2CppDumper](https://github.com/Perfare/Il2CppDumper)
dump of the APK's `libil2cpp.so` and `global-metadata.dat` in `re/il2cpp-v1.23.0/`, with `re/current` linked to it.
`tools/decrypt_master.py` decrypts the master cache to JSON (`data/master/`). Neither folder is tracked.

## License

MIT, see [LICENSE](LICENSE). This covers the code in this repository only. Grisaia Barcarolle X and its
content belong to their rights holders.
