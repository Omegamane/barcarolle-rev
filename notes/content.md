# Content preservation (Phase 1)

## Layout

| Path | What |
|---|---|
| `raw/UnityCache/Shared/<bundle>/<hash128>/__data` | Byte-exact copy of the device's asset-bundle cache (17,694 versions of 17,618 bundles, 4.86 GB). Source of truth; the server will serve these. |
| `notes/asset_inventory.json` | name, Hash128, size, CDN path for every cached bundle (`tools/asset_inventory.py`). |
| `data/master/*.json` | Decrypted master data (`tools/decrypt_master.py`). |
| `extracted/assets/<bundle path>/` | Plain files exported from every bundle (`tools/extract_assets.py`). |
| `extracted/story/` | Every adventure script as readable text, ordered by the master tables, plus `story.json` (`tools/export_story.py`). |

## Rebuild

```sh
PYTHONPATH=.pydeps python3 tools/extract_assets.py raw/UnityCache/Shared extracted/assets   # resumable; -j N, --only PREFIX
python3 tools/export_story.py extracted/assets data/master extracted/story
```

## Results (2026-12-06)

All 17,618 bundles extracted without errors (5.4 GB): 9,227 PNG, 13,064 Ogg, 682 MP4,
531 SpriteStudio `.ssbp`, 523 scripts + 523 synopses, 9,148 MonoBehaviour JSON.
Run time about 6 min with 11 workers. If several workers start FMOD at once, a few clips can fail
with `FmodError: OUTPUT INIT` (no sound card under WSL); a rerun picks up only the failed bundles.

Coverage against master data:
- Story: all 523 referenced scripts are present; every voiced story line has its clip
  (2 voice ids in scripts are absent from SoundVoice itself: 4710038, 4710045).
- All 113 units have harem stills and movies. One story background is missing: `bg_adv_8009`.
- Voices overall: 13,073 of 14,885 SoundVoice ids are cached. The 1,812 missing are mostly
  `unit/*/ui/limited_time` seasonal home-screen lines plus some `adv/*/common` lines that no cached script uses.
- Requested by the client but not cached (seen in the 2026-12-06 home-screen run): `ui/title/top_base_bg/title_x_001`,
  `ui/banner/banner_image0006`, `ui/information_visual/visual/info_gachaimage_gch0006` and `gch0084`.
- Master data: **Mission (m!40), Gacha (m!42) and PremiumTarget (m!212) are missing.** Their cache files are
  byte-identical copies of m!41, m!43 and m!211 in the original app data. See protocol.md, "Master data delivery".
- Voice bundle rule: `assetBundleName` set means `sound/voice/<dir>/<assetBundleName>.assetbundle`,
  one clip per bundle; empty means `sound/voice/<dir>.assetbundle` holding every clip in that directory.

## What is in the bundles

| Bundle path | Content | Exported as |
|---|---|---|
| `adventure/eventdata/eventdataNNNNNNN.evsc` | Adventure scripts (EVSC bytecode, below) | `.evsc` raw; text via export_story |
| `adventure/adv_str_data/adv_str_NNNNNNN.strd` | Episode synopsis (STRL) | `.strd` raw; shown in story text |
| `adventure/advbg/bg_adv_NNNN` | Story backgrounds 1136x640 | PNG |
| `adventure/advstill/advstillUUUU/stillUUUU_EE_NN` | Event CGs per unit/episode | PNG |
| `adventure/advcharacter/advcharacterNNNN` | Story sprites: body (face cut out) + face overlays `_fac_NN` | PNG (composite at runtime) |
| `movie/harem/charaUUUU/movieUUUU_EE_NN.mp4` | Episode animations | MP4 (TextAsset bytes) |
| `movie/title/op_gps_dgs.mp4` | Opening movie | MP4 |
| `sound/bgm/{adv,battle,ui}` | BGM (FMOD Vorbis) | Ogg Vorbis |
| `sound/se/...` | SE (FMOD ADPCM/Vorbis) | Ogg Vorbis |
| `sound/voice/adv/<chara>/<ep>/`, `sound/voice/unit/NNNN/{battle,ui}` | Voices | Ogg Vorbis |
| `ui/standing_chara/{base,full}` | Unit standing art | PNG |
| `ui/card/*` | Unit cards, icons, items, cores | PNG |
| `ss/*` | SpriteStudio 6 animations (`.ssbp` + cellmap textures) | `.ssbp` raw + PNG |
| `ui/*` prefabs | UI layouts | PNG + MonoBehaviour JSON |

Audio is decoded through FMOD (UnityPy + fmod_toolkit) and re-encoded with ffmpeg
libvorbis q6; the original FSB5 streams remain in `raw/`.

## EVSC4.00 (adventure scripts)

Classes `GameFrame.EVSCHeader`, `EVSCCommand`; enums `EVSCCommandType`,
`EVSCSystemInstructionNo`, `AdvUserInstructionNo` in dump.cs. Decoder: `tools/evsc.py`.

```
0x00 'EVSC4.00'
0x08 u32 commandOffset (0x2C), commandCount, stringOffset, stringSize,
         debugInfoOffset, debugInfoCount, debugStringOffset, debugStringSize, requestStackSize
commands: commandCount x { u8 type; u8 pad[3] = FF; u32 value }
  type 0 INSTRUCTION: value = no | argc << 16; followed by argc operands
  type 1 INTEGER (i32)  2 FLOAT  3 STRING (offset into string table)  4 STACK_VARIABLE
  operands may themselves be INSTRUCTIONs (prefix expressions: IF(NOTEQUAL(var-1, 1), 936))
strings: NUL-terminated UTF-8; `$n` = line break in message text
no < 30: system (ADD..NOP, GOTO=20, END=21, IF=22); no >= 30: AdvUserInstructionNo + 30
```

Main instructions as seen in data:

| Instr | Args |
|---|---|
| READ_MESSAGE | speaker, text, 23 (font size?), 0, soundVoiceId |
| BG_DISP | background id (`bg_adv_NNNN`) |
| BGM_START / BGM_STOP | soundBgmId, ? / ? |
| SE_START / SE_STOP | soundSeId, ? |
| CHARA_DISP_REGISTRATION | slot/charId, resource id, face no, ?, ?, ? |
| STILL_DISP_REGISTRATION | slot, still id, ... |
| MOVIE_PLAY | movie no, ?, ? |
| FILE_LOAD | kind (5 voice, 7 bgm, ...), id, ? (preloads at script start) |
| BRANCH_DISP / BRANCH_RESULT | choice texts / returns the chosen index |

Voice id -> clip: `SoundVoice.formatId` -> `SoundVoiceFormat` (`directoryPath`, `assetDataName`
with `{1:D4}` = argument1); bundle lives under `sound/voice/<directoryPath>/`.

Adventure ids -> scripts (`eventdata%07d`):

| Range | Referenced by |
|---|---|
| 1000xxx | `MainQuestEpisode.openingAdventureId` (chapter = `MainQuestChapter`) |
| 2000xxx | `RaidEventStory.openingAdventureId` (per `RaidEvent`) |
| 3000xxx | `CookingEpisode.adventureId` |
| UUUEE (101..) | `Harem.adventureId` (unit episodes; stills/movies `advstillUUUU`, `movie/harem/charaUUUU`) |
| 91–94 | prologue / tutorial (not in a table) |

## STRL1.00 (synopses)

`'STRL1.00'`, u32 count, then per entry u32 id, u32 n, NUL-terminated UTF-8. Decoder: `tools/strl.py`.
