# Admin page and accounts

## Opening the admin page

- **Server on your PC:** open <http://127.0.0.1:8081/admin/> on the same computer. `-admin ADDR` changes the
  address; it must stay a loopback address, so other devices can't reach it. `-admin ""` turns it off.
- **Server inside the APK (phone):** connect the phone with adb and run `barcarolle admin` on the PC. It forwards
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
- **Starting over:** the title screen's delete-data button gives the device a new guest. The old account stays on
  the server; the admin page shows it and can delete it.

[Back to the README](../README.md)
