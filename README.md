# barcarolle-rev

**Grisaia Barcarolle X** was a mobile game by DMM that closed in 2023. This project brings it back. It replaces
the game's online server, so the original Android app runs again on your own phone or emulator, with no
internet connection.

> **This is an unofficial fan project.** It isn't made, approved or supported by DMM or by anyone else who made
> or owns the game. Please don't ask them for help with it.
>
> **This repository contains no game files.** You need your own copy of the game: the app, and the data a
> phone downloaded while the game was still running. It is for personal and preservation use. Running a server
> for a closed game is a legal grey area in many places. **Don't share the game's files, its data or the
> modified app you make with this project.**

## What works

**This is an early preview, so expect bugs.** Not every feature has been tested from start to finish yet, and the
phone version has been tried on only one real phone. Save a [backup](#admin-page-backups-and-moving-accounts) of
your account now and then.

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
- **The game's data from a phone that played it**: the app's data folder,
  `Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files` (about 5 GB).
- **A computer** running Windows or Linux.
- **An Android phone** (Android 6 or later, with about 6 GB free) on the same Wi-Fi as the computer, **or an Android emulator** on
  the computer.

## Getting started

1. **Download** `barcarolle-<version>-windows.zip` (or `-linux.zip`) from the newest version on the
   [Releases page](https://github.com/Omegamane/barcarolle-rev/releases) and unzip it on a drive with about 6 GB free,
   in a short folder such as `D:\barcarolle` (Windows can't handle the game's long file paths in deep folders).
   Windows may warn about an unknown publisher, because the program isn't signed. You can also
   [build it yourself](docs/desktop.md).
2. **Put your game files** in its `game-files` folder: the `.apk`, and the `w.dgs.rel.mas` and `UnityCache`
   folders from the phone's `files` folder. Or leave them where they are: in step 4 the menu asks for their folder,
   and you drag it onto the window. If Windows says "Destination Path Too Long" while copying, use that instead.
3. **Start `barcarolle`** (on Windows, double-click `barcarolle.exe`). A menu opens:

   ```
     1. Prepare the game files (once; a few minutes)
     2. Phone: make the app, install it and copy the game data
     3. Phone: copy missing game data again (if a screen won't open)
     4. Phone: open the admin page
     5. Emulator: make the app and install it, then start the server
     6. Start the server (for the emulator)
     7. Translate the game into English (an editor in your browser)
     0. Quit
   ```

4. **Choose 1**, once. Copying the game files takes the longest; the rest takes about a minute.
5. **Choose 2 for a phone**, or **5 for an emulator**. For a phone, pick **Wi-Fi**: the menu makes the app, you copy
   it to the phone any way you like (cloud drive, chat app, cable) and install it, then open the game while the menu
   waits. The game fetches its data from the computer over Wi-Fi, 10–20 minutes the first time. Two other ways:
   **data apps** (three extra APKs under 2 GB each that you copy over yourself and uninstall afterwards; no network
   needed, [details](docs/phone.md#data-apps-no-network)), or a USB cable with adb (the menu then asks before
   downloading Google's adb tool, and explains how to turn on USB debugging).

On a phone, the server runs inside the app, so the computer isn't needed to play afterwards. Every start shows a
black screen for up to a minute while the game checks its files. With an emulator, the server runs on the
computer: start it again with 6 whenever you play. The phone version has been tested
on an emulator and on one real phone (Android 14).

Good to know:
- **Don't uninstall the game** from the phone: Android deletes its data with it, including your accounts.
  Installing a newer app over it (choose 2 again) keeps everything.
- **Keep the folder:** `build/debug-key` in it signs the app, and a newer app installs over the old one only if
  it has the same key.
- On Android 10 or older, other apps allowed to read your storage can also read the game's data, so install only
  apps you trust on that phone.
- [How the phone version works, and troubleshooting](docs/phone.md).

## Admin page, backups and moving accounts

- **Admin page:** with the server on the computer, open <http://127.0.0.1:8081/admin/>. For a phone, the program
  shows a private link when it makes the app: open it in the phone's browser while the game is running (4 in the menu
  shows it again, or opens the page on the computer with the phone connected).
- **Move to another device:** in the game, menu → 引き継ぎコード gives you a transfer code. Enter it on the other
  device's title screen (アカウント連携).
- **Backups:** the admin page can export an account to a file.

[Everything the admin page can do](docs/admin.md).

## More documentation

| | |
|---|---|
| [docs/status.md](docs/status.md) | What works, and what couldn't be brought back |
| [docs/setup.md](docs/setup.md) | What the menu does, step by step by hand, and the development server |
| [docs/desktop.md](docs/desktop.md) | The `barcarolle` program: the menu, every command, data folders, Windows + WSL, LAN play, packages and releases |
| [docs/phone.md](docs/phone.md) | The server inside the app: how it works, security notes, troubleshooting |
| [docs/translation.md](docs/translation.md) | Translating the game: the editor, seeing it in the game, working together |
| [docs/admin.md](docs/admin.md) | The admin page, account export/import and transfer |
| [docs/development.md](docs/development.md) | Code layout, tests, regression replays, reverse-engineering tools |
| [notes/protocol.md](notes/protocol.md) | How the game talks to its server, every client patch, how each game area works |

## License

MIT, see [LICENSE](LICENSE). This covers only the code written for this project. Grisaia Barcarolle X, its
name, characters and content belong to their rights holders. That includes the game's own names and texts that
appear in this repository, such as the gacha descriptions.
