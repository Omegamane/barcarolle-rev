# barcarolle-rev

**Grisaia Barcarolle X** was a mobile game by DMM that closed in 2023. This project brings it back. It replaces
the game's online server, so the original Android app runs again on your own phone or emulator, with no
internet connection.

> **This repository contains no game files.** You need your own copy of the game: the app, and the data a
> phone downloaded while the game was still running. It is for personal and preservation use. Running a server
> for a closed game is a legal grey area in many places. **Don't share the game's files, its data or the
> modified app you make with this project.**

## What works

Almost the whole game works:
- the story and battles, units and equipment;
- gacha, the shop, missions and login bonuses;
- side content: cooking, expeditions, forging, the tower and boss quests;
- the past events, which come back on a repeating calendar.

New accounts start with the prologue. An admin page lets you give yourself items, unlock content and open any
past event.

A few things are lost for good: some rules only the original server knew, and some art the phone never
downloaded. Buying with real money is turned off. [Full list](docs/status.md).

## What you need

- **The game app, version 1.23.0** (an `.apk` file).
- **The game's data from a phone that played it.** Copy two folders from the app's data folder
  (`Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/`): `w.dgs.rel.mas`, and `UnityCache/Shared`
  (about 5 GB).
- **A computer** (Windows or Linux) with [Go](https://go.dev/dl/) 1.24 or newer and Python 3.10 or newer. On
  Windows, run the commands below in WSL or Git Bash.
- **An Android phone** (Android 6 or later, with about 6 GB free) **or an Android emulator** on the computer.
- **adb**, from Google's free Android "platform tools". It installs the app and copies files to the phone.

## Getting started

### 1. Prepare the game files (once, on the computer)

Put your files in the repository's `raw/` folder:

```
raw/apk/new.apk                the game app
raw/w.dgs.rel.mas/             the data folder of that name
raw/UnityCache/Shared/         the data folder of that name
```

Then run these commands in the repository folder. They install the Python helpers, index the game data,
rebuild a few screens the phone never downloaded, and build the program. Some steps take a few minutes.

```sh
pip install --target .pydeps UnityPy pycryptodome msgpack capstone pyelftools
PYTHONPATH=.pydeps python3 tools/asset_inventory.py raw/UnityCache/Shared notes/asset_inventory.json
PYTHONPATH=.pydeps python3 tools/bundle_deps.py
PYTHONPATH=.pydeps python3 tools/rebuild_ui.py
PYTHONPATH=.pydeps python3 tools/make_manifest.py
tools/build_desktop.sh
```

Everything these commands make stays on your computer, in `build/`. On Windows, the program is
`build/barcarolle.exe`; type that wherever the steps below say `build/barcarolle`.
[What these steps do](docs/setup.md).

### 2a. Play on a phone

The server runs inside the app itself, so once this is done the phone plays without the computer. This has
only been tested on an emulator so far, not yet on a real phone.

1. **Make the app:** `build/barcarolle patch -standalone`. This writes `build/barcarolle-x-standalone.apk`.
2. **Connect the phone:** turn on USB debugging (Settings → About phone → tap "Build number" seven times, then
   Developer options → USB debugging), plug the phone in and accept the prompt on it. `adb devices` should list it.
3. **Install the app:** `adb install -r build/barcarolle-x-standalone.apk`. Start the game once, then close it
   after about 20 seconds (a black screen is fine at this point).
4. **Copy the game data:** `build/barcarolle push`. The first time takes 10–15 minutes.
5. **Play.** The first start after copying takes a few minutes. After that, every start shows a black screen for
   up to a minute while the game checks its files.

Keep `build/debug-key/`: a newer version of the app installs over the old one only if it is signed with the
same key. **Don't uninstall the game**: Android deletes its data with it, including your accounts. On Android 10
or older, other apps allowed to read your storage can also read the game's data, so install only apps you trust
on that phone. Read
[how the phone version works](docs/phone.md) and its [troubleshooting](docs/phone.md#troubleshooting).

### 2b. Play on an emulator, with the server on the computer

1. **Make the app:** `build/barcarolle patch`. This writes `build/barcarolle-x-patched.apk`, which connects to
   `10.0.2.2:8080` (the emulator's address for the computer it runs on).
2. **Install the app:** `adb install -r build/barcarolle-x-patched.apk`.
3. **Start the server:** run `build/barcarolle` (on Windows, double-click `build/barcarolle.exe`), and leave it
   running.
4. **Play.**

To play on a phone over Wi-Fi with the server on the computer, see [the desktop program](docs/desktop.md).

## Admin page, backups and moving accounts

- **Admin page:** with the server on the computer, open <http://127.0.0.1:8081/admin/>. With the server in the
  phone, connect the phone and run `build/barcarolle admin`.
- **Move to another device:** in the game, menu → 引き継ぎコード gives you a transfer code. Enter it on the other
  device's title screen (アカウント連携).
- **Backups:** the admin page can export an account to a file.

[Everything the admin page can do](docs/admin.md).

## More documentation

| | |
|---|---|
| [docs/status.md](docs/status.md) | What works, and what couldn't be brought back |
| [docs/setup.md](docs/setup.md) | The manual setup with the Python tools and the development server |
| [docs/desktop.md](docs/desktop.md) | The `barcarolle` program: every command, data folders, Windows + WSL, LAN play, release builds |
| [docs/phone.md](docs/phone.md) | The server inside the app: how it works, security notes, troubleshooting |
| [docs/admin.md](docs/admin.md) | The admin page, account export/import and transfer |
| [docs/development.md](docs/development.md) | Code layout, tests, regression replays, reverse-engineering tools |
| [notes/protocol.md](notes/protocol.md) | How the game talks to its server, every client patch, how each game area works |

## License

MIT, see [LICENSE](LICENSE). This covers the code in this repository only. Grisaia Barcarolle X and its
content belong to their rights holders.
