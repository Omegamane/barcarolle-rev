# Admin page and accounts

## Opening the admin page

- **Server on your PC:** open <http://127.0.0.1:8081/admin/> on the same computer. `-admin ADDR` changes the
  address; it must stay a loopback address, so other devices can't reach it. `-admin ""` turns it off.
- **Server inside the APK (phone), without a PC:** when the menu (or `barcarolle patch -standalone`) makes the app, it
  shows a private link, `http://127.0.0.1:8081/admin/#` and a code. Send it to the phone. Open the game, switch to
  the phone's browser and open the link there; a bookmark keeps it. Menu choice 4 shows the link again, and later
  apps made in the same folder keep it.
  - Android puts the game to sleep about a minute after you leave it. The page then says that the game isn't
    answering: switch to the game for a moment and come back. A change sent to a sleeping game is not made later.
  - Keep the link to yourself: whoever has it can change the accounts in the game on that phone. Open it only while
    the game is running. Otherwise another app could take the page's place and read the code.
  - For a new link, delete `adminCode` from `state/desktop.json`, make the app again and install it over the old one.
- **Server inside the APK (phone), from a PC:** connect the phone with adb and run `barcarolle admin` on the PC. It forwards
  the page to `http://127.0.0.1:8091/admin/` (`-port`) and opens it in your browser. The page needs a key that only
  the game and adb can read, because any other app on the phone could reach its port. The program reads the key
  for you, and the browser keeps it in a cookie. Use `-adb PATH` when adb isn't found, and `-s SERIAL` when more
  than one device is connected.

## What it can do

- List the accounts.
- Give items, stones, gold, units or event currency.
- Unlock the main story, every event's stories in Memories, every unit, or every title/icon/background.
- Reset an account to a fresh start (the device stays signed in), or delete it (that device then needs
  `adb shell pm clear jp.co.fanzagames.grisaia_barcarolle_x`).
- **Open any past event now.** The replayed 2022–23 calendar moves by whole weeks so that event is on, with its
  shop and event gacha. This is saved in `state/calendar.json`; "Back to the normal rotation" undoes it.

The game shows changes after a screen change; restarting the app always shows everything.

## Saving and moving an account

- **Export and import:** the admin page saves one account's game data to a JSON file, and loads such a file onto
  whatever account a device is signed in as (that device keeps its login). Exports hold no login credentials.
- **Move to another device:** issue a transfer code in the game (menu → 引き継ぎコード) or on the admin page
  ("Move to another device"). The password is 4–20 letters and digits. Enter both on the new device's title screen
  (アカウント連携). The old device is then signed out.
- **Backups on a phone:** `adb pull /sdcard/Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files/barcarolle/state`
  copies every account on the phone.
- **Automatic daily copy:** beside `state/users.json` the server keeps `users.json.daily`, renewed once a day while someone
  plays. If the save file is ever damaged (a crash of the phone or PC, a power cut), the next start uses the copy, so at most about a day
  of play is lost, and keeps the damaged file as `users.json.damaged-<date>`. The copy is on the same device: it doesn't
  replace a backup of your own. To go back to it by hand, close the game, then copy it over `users.json`.
- **Starting over:** the title screen's delete-data button gives the device a new guest. The old account stays on
  the server; the admin page shows it and can delete it.

[Back to the README](../README.md)
