# Setting up from the repository

The manual route, step by step, with the Python tools and the development server (`cmd/server`). The
[README](../README.md) has the short version; the [desktop program](desktop.md) does steps 3–5 in one executable.

## What you need

- **The client APK, v1.23.0** (versionCode 1230000). v1.0.5 also patches, but the cached data is from the newer build.
- **The game's app data** from a device that played it: the `files/` folder of the app, specifically
  - `files/w.dgs.rel.mas/` (the encrypted master data cache)
  - `files/UnityCache/Shared/` (the asset bundle cache, about 5 GB)
- **Go 1.24+**, **Python 3.10+**, `openssl`.
- An **Android emulator** (an x86_64 AVD with ARM translation works) or an arm64 phone.

Python dependencies go in a local folder, and the tools run with `PYTHONPATH=.pydeps`:

```sh
pip install --target .pydeps UnityPy==1.25.4 Pillow==12.3.0 pycryptodome==4.7.0 msgpack==1.2.4 capstone pyelftools
```

## Steps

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
   request logs to `logs/`. Run `./build/server -h` for the flags. The admin page is at
   <http://127.0.0.1:8081/admin/>: see [Admin page and accounts](admin.md).
   If the device reaches the server at another address than the emulator's `http://10.0.2.2:8080` (a phone on
   the LAN), pass that address as `-public-url`: the help screen's pages are linked under it.

5. **Install and start the game:** `adb install build/barcarolle-x-patched.apk`. A new guest account plays
   the prologue first, then starts with two units and some free stones (`-skip-tutorial` on the server skips the prologue).

## Emulator notes

- **Magenta UI:** v1.0.5 drew some screens magenta with Vulkan on, because the newer bundles' shaders have no
  Vulkan variant. v1.23.0 is built for OpenGL ES only, so it shouldn't happen any more. If it does, turn emulator
  Vulkan off (`Vulkan = off` in `~/.android/advancedFeatures.ini`, then cold boot).
- The emulator reaches the host only through IPv4 listeners, which is why the server binds `tcp4`.
- If bad master data ever got cached on the device, fix it on the server and clear the app's data
  (`adb shell pm clear jp.co.fanzagames.grisaia_barcarolle_x`). This also creates a new guest account.

[Back to the README](../README.md)
