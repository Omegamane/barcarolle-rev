# What works

What the revived game can do today, and what could not be brought back.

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
| Screens the device never downloaded (item list, name/comment/title/party-name dialogs, auto-edit, recipe sale, ranking rewards, transfer code screens, help) | rebuilt from cached parts by `barcarolle prepare` |
| Admin page: give items, unlock content, reset or delete accounts, open any past event | works |
| Account transfer codes, in-game data delete, account export/import (admin page) | works |
| Prologue with its two training battles for new accounts, menu entries for transfer codes and back to the title | works |
| The server inside the APK, so a phone plays without a PC (see "Playing on a phone") | works on an emulator and one real phone (Android 14) |

## What can't come back as it was

- **The original server's rules are lost.** Anything the client doesn't compute itself (drop rolls, a few
  rewards and limits) is rebuilt from the master data plus judgement. Each source file's header says
  which rules come from the client and which are guesses.
- **Lost master tables.** The device cache never held the Mission and Gacha tables. Gacha is rebuilt from
  the cached banner art (the pull rates are the original ones; prices are guesses). Missions are new
  content that keeps the original numbering.
- **Some screens had to be rebuilt.** Thirteen UI bundles were never downloaded by the device the data came from.
  `internal/prepare` builds stand-ins from parts of cached screens (layouts are new, the art is the game's
  own). The help screen lists every topic, but its pages were on the closed official site, so each topic shows a
  placeholder page served by the server for now. The ExShop screen is rebuilt too, but this client version never shows a way to open it. The prologue's training battles
  lost their guide scripts and tap overlays; the stand-ins have new guide text, and the
  tutorial boss's entrance art is a recoloured copy of its sibling's. The unit core cards that were
  missing (27 of 113) are made from the units' portraits. Some other card and banner art was never cached at all and stays blank.
- **Real-money purchases** stay unreachable. Every gem pack's sale period has ended, and the payment
  endpoints refuse. Shop goods that were sold for paid gems cost the same number of free gems instead.

[Back to the README](../README.md)
