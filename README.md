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
| Raid events | built and unit-tested, not yet tried in the game |

Some things can't come back as they were:

- **The original server's rules are lost.** Anything the client doesn't compute itself (drop rolls, a few
  rewards and limits) is rebuilt from the master data plus judgement. Each source file's header says
  which rules come from the client and which are guesses.
- **Lost master tables.** The device cache never held the Mission and Gacha tables. Gacha is rebuilt from
  the cached banner art (the pull rates are the original ones; prices are guesses). Missions are new
  content that keeps the original numbering.
- **Some screens are blank.** Nine UI bundles were never downloaded by the device the data came from
  (ExShop; the name, comment, title and party-name dialogs; unit auto-edit; the forging recipe sale; the
  ranking event reward list; the item list).
- **Real-money purchases** stay unreachable. Every gem pack's sale period has ended, and the payment
  endpoints refuse. Shop goods that were sold for paid gems cost the same number of free gems instead.

## What you need

- **The client APK, v1.23.0** (versionCode 1230000). v1.0.5 also patches, but the cached data is from the newer build.
- **The game's app data** from a device that played it: the `files/` folder of the app, specifically
  - `files/w.dgs.rel.mas/` (the encrypted master data cache)
  - `files/UnityCache/Shared/` (the asset bundle cache, about 5 GB)
- **Go 1.22+**, **Python 3.10+**, `openssl`.
- An **Android emulator** (an x86_64 AVD with ARM translation works) or an arm64 phone.

Python dependencies go in a local folder, and the tools run with `PYTHONPATH=.pydeps`:

```sh
pip install --target .pydeps UnityPy pycryptodome msgpack capstone pyelftools
```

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
   PYTHONPATH=.pydeps python3 tools/make_manifest.py      # writes build/assetbundles/DmmAndroid
   ```

3. **Patch the client** to talk to your server. For the emulator, the host is `10.0.2.2`; for a phone,
   use your PC's LAN address. The URL can be at most 34 bytes.

   ```sh
   PYTHONPATH=.pydeps python3 tools/patch_client.py --root http://10.0.2.2:8080
   ```

   This writes `build/barcarolle-x-patched.apk`, signed with a throwaway key kept in `build/debug-key/`
   (keep it so `adb install -r` can upgrade later). The patches force guest login, change the server
   URL, allow plain HTTP and skip the DMM SDK's online start-up. `notes/protocol.md` ("Client patches needed") lists them.

4. **Run the server** from the repository root:

   ```sh
   go build -o build/server ./cmd/server && ./build/server
   ```

   It listens on IPv4 `0.0.0.0:8080`. Player data goes to `state/users.json` (delete it to start over) and
   request logs to `logs/`. Run `./build/server -h` for the flags.

5. **Install and start the game:** `adb install build/barcarolle-x-patched.apk`. A new guest account starts
   with the tutorial done, two units and some free stones.

### Emulator notes

- **Magenta UI:** some shaders in the newer bundles have no Vulkan variant. Turn emulator Vulkan off
  (`Vulkan = off` in `~/.android/advancedFeatures.ini`, then cold boot).
- The emulator reaches the host only through IPv4 listeners, which is why the server binds `tcp4`.
- If bad master data ever got cached on the device, fix it on the server and clear the app's data
  (`adb shell pm clear jp.co.fanzagames.grisaia_barcarolle_x`). This also creates a new guest account.

## Layout

| Path | What |
|---|---|
| `cmd/server` | the server's entry point |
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

## Reverse-engineering tools

The `tools/` scripts that read the client (`il2dis.py`, `dis.sh`, `xref.sh`, `refresh_targets.py`,
`gen_api_spec.py`, `gen_server_tables.py`) expect an [Il2CppDumper](https://github.com/Perfare/Il2CppDumper)
dump of the APK's `libil2cpp.so` and `global-metadata.dat` in `re/il2cpp-v1.23.0/`, with `re/current` linked to it.
`tools/decrypt_master.py` decrypts the master cache to JSON (`data/master/`). Neither folder is tracked.

## License

MIT, see [LICENSE](LICENSE). This covers the code in this repository only. Grisaia Barcarolle X and its
content belong to their rights holders.
