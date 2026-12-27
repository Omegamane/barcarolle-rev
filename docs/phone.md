# The server inside the APK (phones)

How the phone version works. The [README](../README.md#getting-started) has the steps; the menu (choices 2–4) runs the commands below for you.

`barcarolle patch -standalone` writes `barcarolle-x-standalone.apk`: the server runs on the phone itself,
started with the game, and the game connects to `http://127.0.0.1:8080`. How it works:
- The server is packed as `lib/<abi>/libbarcarolle.so` (a static Linux build for arm64, 32-bit ARM and, for x86_64
  emulators, `libbarcarolle_x86_64.so`). Android unpacks it on install.
- A small `classes2.dex` (written by the patcher, no Android SDK needed) subclasses the game's `Application` and
  starts the server.
- The server's data (master data, manifest, rebuilt screens, help pages: 8 MB) is in `assets/barcarolle/`. The
  menu asks whether your accounts and event calendar should go in too (default: no), as a starting point for a phone
  that has none. They carry their login tokens, so anyone you give that app to could play as you. The `patch` command
  includes them unless you pass `-no-accounts`.
- The server keeps its accounts and logs in `Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/barcarolle/`.
  `adb pull` copies them for a backup. On Android 10 and older, any app with storage permission can also read and
  change that folder, including the accounts, the login tokens and the admin key. `server.log` warns about it. Install
  only apps you trust on such a phone.
- The admin page needs a key, because any other app on the phone could reach its port. The server makes the key on
  its first start and keeps it in that folder, where only the game and adb can read it. Without a PC, open the private
  link shown when the app was made in the phone's browser ([Admin page](admin.md)). From a PC, connect the
  phone with adb and run `barcarolle admin` on the PC: it forwards the page to `http://127.0.0.1:8091/admin/`
  (`-port`) and opens it with the key. The browser keeps the key in a cookie. Use `-adb PATH` when adb isn't on
  the PATH, and `-s SERIAL` when more than one device is connected.

A built translation can go in too (the menu asks; about 2 MB): its files, and copies of the originals they replace, so the player can switch the
language in the game's help screen ([Translating the game](translation.md)).

The 5 GB of game bundles don't go in the APK. The game loads them from its Unity cache, and asks the server
only for the ones it lacks. adb can't write into that cache, because the game creates its folders without group
write access. So `barcarolle push` copies them into the server's folder instead. Install the APK, start the game
once (it makes its folders and the admin key), then, with the phone on adb:

```sh
adb install -r barcarolle-x-standalone.apk     # then start the game once and close it
barcarolle push                                # -adb PATH, -s SERIAL as for admin
```

`push` stops the game, compares the data folder's `cache/` with the bundles already on the phone and sends only
the missing ones (all of them the first time: a few minutes, up to 15 with a slow cable; `-all` sends everything
again). They go in parts of about 500 MB, which the phone unpacks one by one, so the PC and the phone each need that
much space on top. When the connection drops, it tries again. If it still fails, run it again: it goes on where it
stopped. When the phone has every bundle, it says so and sends nothing.

On its next start, the server moves the bundles into the game's Unity cache, which takes no extra space. Until each
one has moved, the server sends it over HTTP. If the game's cache has fewer than about 17,000 bundles, `server.log`
starts with a warning, and screens whose bundles are missing won't open. Even an emulator that already played
against the desktop server needs this step: the game caches only the bundles it has opened.

With the full cache, the game shows a black screen for up to a minute at every start (about 60 s on an x86_64
emulator). Unity is checking its cache, and the original game did the same.

The APKs are signed with the same key, so installing one over the other keeps the game's data. Each patched APK also gets a new `buildDate` in
`boot.config`, derived from the server address. Without it, Unity would keep its extracted copy of the client
metadata, and with it the server address of the first patched APK the device ran.

## Wi-Fi transfer (no cable)

On Android 11 and newer, no other app may write into the game's folder, so a file manager can't copy the game
data there. Instead, the menu's choice 2 → Wi-Fi makes the app with a small `transfer.json` inside: a random code,
the computer's home-network addresses and the size and SHA-256 checksum of every bundle the game uses. While the
menu waits, the computer shares exactly those files on port 8095, read-only, to requests carrying the code.

On the phone, the server inside the app fetches the bundles it lacks from the first address that answers (it keeps
looking for 30 minutes), with four connections. It checks each file's size and checksum before writing it into the
game's cache, so nothing else on the network can slip in a changed file. A bundle the game asks for before it
arrived is fetched first, so the game works during the transfer. When the phone has every bundle it tells the
computer, and from then on it never touches the network. Progress is in `server.log`.

- Both must be on the same network. A guest Wi-Fi that isolates devices won't work.
- On Windows, allow barcarolle on private networks if the firewall asks.
- The Linux program inside WSL can't be reached by the phone: use `barcarolle.exe`.
- Choice 3 → Wi-Fi shares again with the same code (for missing bundles later). If the computer's address
  changed, make the app again with choice 2 and install it over the old one; nothing is lost.

## Data apps (no network)

For a phone that can't reach the computer: choice 2 → data apps writes the game's bundles into three
**data apps** (`build/data-apps/barcarolle-data-N-of-3.apk`, 1.9, 1.9 and 0.8 GB), next to the game app. They
are ordinary APKs with no code and no icon: copy them to the phone any way you like (a USB stick, a cloud drive,
Quick Share; each is under 2 GB, which chat apps and drives commonly accept), install them, and open the game.

At every start, the game's start-up code asks Android for the data apps' APK files (the game's manifest names
them in `<queries>`, which Android 11+ requires to see another app; it is no permission). The server inside the
game copies the bundles its cache lacks out of them, and copies a bundle the game asks for first right away.
`server.log` says when it's done ("data apps: done"); uninstall the data apps then. The game keeps its copy.

- Space: the data apps and the game's copy take 4.5 GB each, so about 9.5 GB must be free for a while. With less,
  install one data app at a time: install it, open the game for a few minutes (on the emulator a 1.9 GB data app took under 1.5 minutes),
  close it, uninstall it, then the next. The title may stay white until the last one is copied.
  From v0.1.0-rc.12, the game also runs with all three installed and too little space to copy them:
  it copies only the files it needs, so keep the data apps installed. `server.log` says so.
- Too early? Uninstalling before the copy finished does no harm: install the data apps again and open the game.
- Needs a game app from v0.1.0-rc.4 or later (older ones don't look for data apps). Choice 3 → data apps makes
  only the data apps, for an app installed earlier.
- `barcarolle data-apps` makes them from the command line.

## Troubleshooting

- **Only a black screen, for more than 10 minutes:** apps made with v0.1.0-rc.4 or older can't start their server on
  many phones. Make the app again with a newer version (choice 2) and install it over the old one; nothing is lost.
- **A screen won't open:** a bundle is missing. Choose 3 in the menu (Wi-Fi, cable or data apps); it sends only what's missing.
  `server.log` (in `Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/barcarolle/`) starts with a warning
  when the game's cache looks incomplete.
- **"adb not found":** put the platform tools' folder on the PATH, or next to the program as `platform-tools/`,
  or pass `-adb PATH`.
- **Wi-Fi: the phone never connects:** check both are on the same network (not a guest network), that the
  firewall allowed barcarolle, and that the menu is still sharing. `server.log` lists the addresses tried.
- **"the server inside the APK hasn't run on this phone":** start the game once after installing, then try again.
- **More than one device connected:** pass `-s SERIAL` (from `adb devices`).
- **Don't uninstall the game** unless you've backed up `state/`: Android deletes its `Android/data` folder with it,
  including the accounts and the 5 GB of bundles. Installing a new APK over the old one (`adb install -r`) keeps them.

[Back to the README](../README.md)
