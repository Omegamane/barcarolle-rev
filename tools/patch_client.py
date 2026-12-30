"""Patch the Grisaia Barcarolle X APK (v1.23.0, or v1.0.5) to talk to our own server.

    PYTHONPATH=.pydeps python3 tools/patch_client.py [--root http://10.0.2.2:8080] [--out build/...apk]
    PYTHONPATH=.pydeps python3 tools/patch_client.py --verify build/barcarolle-x-patched.apk

Patches (see notes/protocol.md, "Client patches needed"); each one checks the original
bytes first and aborts on any mismatch. Offsets differ per build: PROFILES holds them, and the
profile whose original bytes match the input APK is used (offsets below are v1.0.5's):
  1. lib/arm64-v8a/libil2cpp.so @0xDF2218: mov w9,#1 -> mov w9,#2 (guest login, direct HTTP).
  2. global-metadata.dat: the one 'https://game.grisaia-barcarolle.jp' string literal -> --root.
  2b. boot.config: buildDate -> buildDate + 1 + crc32(root). Unity extracts global-metadata.dat to
     Android/data/<package>/files/il2cpp/ and extracts it again only when buildDate (kept in il2cpp/unity.ver)
     changes, so without this a device keeps the server address of the first patched APK it ran.
  2c. lib/*/libunity.so: the option xrsdk-pre-init-library made impossible to give (CVE-2025-59489: another
     app could start the game with it and run its own code inside; fixed in Unity 2021.1.29f1).
  3. res/xml/network_security_config.xml: the two cleartext domains (dmm.com, dmm.co.jp) -> the root's host
     and localhost (127.0.0.1 if the host is localhost), so the game may use plain HTTP to our server only.
     (Until 2026-12-08 the manifest pointed at app_network_security_config instead: cleartext to every host.)
  4. classes.dex: skip the DMM SDK's online boot in com.dmm.asdk.api.ui.DmmMainActivity (the
     launcher activity). onCreate no longer starts InitializeEndpointsJob (DMM endpoint fetch ->
     store version check -> DMM login; offline it ends in the "通信環境をお確かめ..." dialog) or the
     Aiad ad-tracker boot, and calls complete() directly, which launches UnityPlayerProxyActivity.
     complete() no longer sends the DMM page-view ping. Dex SHA-1 and Adler-32 are recomputed.
  v1.23.0 only (lib_extras_1230): the title screen's transfer button, transfer codes over HTTP, header menu entries
     引き継ぎコード and タイトルへ, the day border (05:00) in Japan time as on the server, and with
     --skip-tutorial-battles the prologue without its two training battles (otherwise their guide bundles come from barcarolle prepare).

Then it rewrites the zip itself: untouched entries are copied as raw compressed bytes,
patched ones are recompressed with their original method, stored entries are aligned
(4 bytes; 4096 for stored .so), the old signature is dropped, and the result is signed with
JAR (v1, needed for minSdk 23) and APK Signature Scheme v2 using a throwaway key kept in
--key-dir (created with openssl on first use; keep it to allow `adb install -r` upgrades).
Needs: pycryptodome (in .pydeps), openssl. jarsigner is used for verification if present.
"""
import argparse
import base64
import hashlib
import os
import shutil
import struct
import subprocess
import sys
import tempfile
import zipfile
import zlib

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from axml import strings as axml_strings  # noqa: E402

from Crypto.Hash import SHA256  # noqa: E402
from Crypto.PublicKey import RSA  # noqa: E402
from Crypto.Signature import pkcs1_15  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DEFAULT_APK = os.path.join(REPO, "raw", "apk", "new.apk")  # v1.23.0; v1.0.5 is raw/apk/v1.0.5.apk
DEFAULT_OUT = os.path.join(REPO, "build", "barcarolle-x-patched.apk")
DEFAULT_KEYDIR = os.path.join(REPO, "build", "debug-key")
DEFAULT_ROOT = "http://10.0.2.2:8080"

LIB = "lib/arm64-v8a/libil2cpp.so"
LIB_OFF = 0xDF2218
LIB_OLD = bytes.fromhex("29008052")  # mov w9, #1  (AuthenticationType.DMM)
LIB_NEW = bytes.fromhex("49008052")  # mov w9, #2  (AuthenticationType.Guest)

META = "assets/bin/Data/Managed/Metadata/global-metadata.dat"
META_OLD = b"https://game.grisaia-barcarolle.jp"

MANIFEST = "AndroidManifest.xml"
NSC = "res/xml/network_security_config.xml"
NSC_DOMAINS = ("dmm.com", "dmm.co.jp")

DEX = "classes.dex"
# (file offset, original bytes, replacement, what). Offsets from `dexdump -d` of the v1.0.5 classes.dex.
DEX_PATCHES_105 = [
    (0x31F918, "5540 1f74 7110 4786 0000", "0000 0000 0000 0000 0000",
     "DmmMainActivity.complete@0x20: iget-boolean isGuestPlay; invoke-static DmmSdk.sendPv -> nop x5"),
    (0x320038, "2200 4110 1201 7030 0d88 3001 2202 3010 7030 e287 3204 6e30 0e88 1002",
     "0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000",
     "DmmMainActivity.onCreate@0x24: new InitializeEndpointsJob(...).start(...) -> nop x14"),
    (0x32007E, "6e10 3588 0300 0c04 7110 f08b 0400 0a04 3804 0600 7100 a386 0000 2804 7100 a186 0000",
     "7010 2d88 0300 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000",
     "DmmMainActivity.onCreate@0x47: isFirstBoot/AiadSdkWrapper.boot -> invoke-direct {this} complete(); nop x14"),
    # com.dmm.asdk.unity.NativePlugin getters read state that only the skipped DMM boot/login fills in
    # (CONSUMER_INFO, PORTAL_APP_ENDPOINTS, SOCIAL_API_ENDPOINTS) and throw DmmSdkNotInitializedException.
    # The C# side (DMM.Unity.AndroidNativePlugin.SetUp, 0x1180A50) catches that and calls NativePlugin.reboot,
    # i.e. System.exit(0): a white screen and the app closes. Make each getter return "{}" (string id 0xA5CB):
    # const-string v0, "{}"; return-object v0  (3 code units, replacing new-instance v0 + const/4).
    (0x32CAB4, "2200 fc10 1201", "1a00 cba5 1100", "NativePlugin.getLoginInfoAsJson -> return \"{}\""),
    (0x32CB6C, "2200 fe10 1201", "1a00 cba5 1100", "NativePlugin.getSdkSettingsAsJson -> return \"{}\""),
    (0x32CC20, "2200 0111 1201", "1a00 cba5 1100", "NativePlugin.getSocialApiInfoAsJson -> return \"{}\""),
    (0x32CA48, "2200 fa10 1201", "1a00 cba5 1100", "NativePlugin.getCommunityInfoAsJson -> return \"{}\""),
]

# v1.23.0 (versionCode 1230000): the same code, every patch site 0x30 bytes earlier in classes.dex;
# the "{}" string id is 0xA5CA (was 0xA5CB), DmmMainActivity.complete() is still method 0x882D.
# libil2cpp: the same `mov w9,#1; ...; str w9,[x8,#0x3c]` in App.InitialSetupScene.updateFrame.
DEX_PATCHES_1230 = [(off - 0x30, old, new.replace("1a00 cba5", "1a00 caa5"), what)
                    for off, old, new, what in DEX_PATCHES_105]

PROFILES = {
    "1.0.5": (0xDF2218, DEX_PATCHES_105),
    "1.23.0": (0xEA4B6C, DEX_PATCHES_1230),
}
LIB_OFF, DEX_PATCHES = PROFILES["1.23.0"]  # set by use_profile()
PROFILE = "1.23.0"  # set by use_profile()


# ---------------------------------------------------------------------------- v1.23.0 extras
# A small ARM64 encoder for the menu code below (its output was checked against capstone's
# disassembly when written).
def _imm(v, bits, what):
    if not 0 <= v < (1 << bits):
        raise PatchError(f"arm64: {what} {v:#x} out of range")
    return v


def a_movz_w(rd, imm):  # mov wd, #imm
    return 0x52800000 | _imm(imm, 16, "movz") << 5 | rd


def a_mov_wzr(rd):  # mov wd, wzr
    return 0x2A1F03E0 | rd


def a_mov_x(rd, rm):  # mov xd, xm (31 = xzr)
    return 0xAA0003E0 | rm << 16 | rd


def a_ldr_x(rt, rn, off):  # ldr xt, [xn, #off]
    return 0xF9400000 | _imm(off // 8, 12, "ldr") << 10 | rn << 5 | rt


def a_str_x(rt, rn, off):  # str xt, [xn|sp, #off]
    return 0xF9000000 | _imm(off // 8, 12, "str") << 10 | rn << 5 | rt


def a_str_w(rt, rn, off):  # str wt, [xn|sp, #off]
    return 0xB9000000 | _imm(off // 4, 12, "str") << 10 | rn << 5 | rt


def a_str_x_pre(rt, rn, off):  # str xt, [xn, #off]!
    return 0xF8000C00 | _imm(off, 8, "str pre") << 12 | rn << 5 | rt


def a_movz_x(rd, imm):  # mov xd, #imm
    return 0xD2800000 | _imm(imm, 16, "movz") << 5 | rd


def a_movk_x(rd, imm, shift):  # movk xd, #imm, lsl #shift
    return 0xF2800000 | (shift // 16) << 21 | _imm(imm, 16, "movk") << 5 | rd


def a_add_x(rd, rn, rm):  # add xd, xn, xm
    return 0x8B000000 | rm << 16 | rn << 5 | rd


def a_mul_x(rd, rn, rm):  # mul xd, xn, xm
    return 0x9B007C00 | rm << 16 | rn << 5 | rd


A_RET = 0xD65F03C0


def a_branch(pc, target, link):  # b / bl
    d = (target - pc) >> 2
    if not -(1 << 25) <= d < (1 << 25):
        raise PatchError("arm64: branch out of range")
    return (0x94000000 if link else 0x14000000) | (d & 0x3FFFFFF)


def a_adrp(pc, rd, target):
    d = (target >> 12) - (pc >> 12)
    return 0x90000000 | (d & 3) << 29 | ((d >> 2) & 0x7FFFF) << 5 | rd


# v1.23.0 functions and data used by the menu code (Il2CppDumper names; see notes/protocol.md,
# "Client patches needed", 8-9).
CONCAT = 0x18BE130            # System.String.Concat(string, string)
OBJECT_NEW = 0x92D5B4         # il2cpp_codegen_object_new(Il2CppClass*)
WRITE_BARRIER = 0x92D47C      # il2cpp_codegen_write_barrier(void**, void*)
MENUDATA_CTOR = 0x9F1678      # HeaderMenuPopupTask.MenuData..ctor(uiStr, buttonType, icon, lockIcon, transition, id, option, optionParam, se)
STR_MENU_M_HELP = (0x2A97000, 0xF18)     # GOT slot of the '/menu_m_help' literal (initialized by the .cctor's prologue)
STR_MENU_M_PROFILE = (0x2AA0000, 0xE20)  # '/menu_m_profile'
CCTOR_ARRAY_LEN = 0xCC6D9C    # HeaderMenuPopupTask..cctor: mov w1, #0xb (new MenuData[11])
CCTOR_HOOK = 0xCC74C4         # after entry 10 (help) is stored: ldr x8, [x21]
CAVE = 0x28F2450              # zero padding between the R-X and RW PT_LOAD segments (file offset = vaddr)
TITLE_LINKAGE = 0x1E1EFC0     # TitleMainView.initialize: setButtonGameObjectActive(AccountLinkage, false)
TUTORIAL_BATTLE = 0x1E032C8   # TutorialBattleScene.updateFrame, step TutorialQuestStartInit: bl initTutorialBattle
TUTORIAL_BATTLE_EXIT = 0x1E032D4  # same function: restore the frame, tail-call changeNextTutorialScene (scene 44)
TUTORIAL_DONE_EVENT = 0x1D9CEBC   # UITutorialManager.updateFrame: completed reloaded == 10000 -> AppsFlyer tutorial event
NOT_TAP_ENABLE = 0x1D9D704        # UITutorialManager.setStepChangeNotTapTutorialUIMaskViewEnable(bool)
APPSFLYER_TUTORIAL = 0x1F5506C    # AppsFlyerUtility.sendTutorialTrackEvent(step, bool)
TUTORIAL_CREATE_EXISTING = 0x1D9BBD4  # UITutorialManager.createTask: the singleton exists (x8): class-init check, return it
TUTORIAL_CREATE_RET = 0x1D9BC94       # same function: epilogue, returns x8
TUTORIAL_INITIALIZE = 0x1D9C834       # UITutorialManager.initialize (reloads OwnerRecordUserData, now = completed)
IS_DMM_ENV = 0xFB3010                 # PlatformTypeExtensions.isDmmEnvironment(PlatformType)
TRANSFER_ISSUE_DMM = 0x1DFF82C        # TransferCodeIssueTask.initialize: bl isDmmEnvironment(current platform)
TRANSFER_VERIFY_DMM = 0x1DFFF2C       # TransferCodeVerifyTask.initialize: same
SCROLL_LATE_UPDATE = 0x13D2428        # ScrollRect.LateUpdate: bl get_unscaledDeltaTime ... stp Vector2.zero
UNSCALED_DELTA_TIME = 0x13E9494       # Time.get_unscaledDeltaTime
VECTOR2_ZERO = 0x13DF128              # Vector2.get_zero
MAKE_LOCAL_DATE_TIME = 0x1D4F9AC      # UnixTime.makeLocalDateTime(UnixTime): the device's time zone
DAY_BORDERS = (0xF44BC4, 0xF44CE0, 0xF44EE8)  # DailyCheckUtility.calculateNext{Daily,Weekly,Monthly}UpdateBorderTime: bl it


INSERT_NEW_LINE = 0xB49D7C            # CommonUIUtility.insertNewLine(text, columns): a break every so many characters
MOLDING_OVER_STRING = 0xB49FB4        # CommonUIUtility.moldingOverString(text, columns, rows, last, omission, half, out over)
MOLDING_STRING = 0xB4AA34             # CommonUIUtility.moldingString(text, columns, rows, half): same, drops further rows
SUBSTRING = 0x18CCCD4                 # System.String.Substring(int, int)
INSERT_NEW_LINE_OLD = 0xF81A0FFB      # str x27, [sp, #-0x60]!
MOLDING_OVER_OLD = 0xD10203FF         # sub sp, sp, #0x80
MOLDING_OLD = 0xD10143FF              # sub sp, sp, #0x50


def word_wrap(base):
    """Run at the start of the three functions that break a text after so many characters: a text with a Japanese letter
    (from U+3000 on) goes on as before, any other is returned as it is and its box breaks it between words (details in
    internal/apkpatch/extras.go). Returns the code and its three entry points."""
    words = []
    pc = lambda: base + 4 * len(words)  # noqa: E731

    def entry(fn, old, comment, latin):
        at, to_orig = pc(), []

        def branch(w):
            to_orig.append(len(words))
            words.append(w)
        if comment:  # the profile's comment (14 columns, 5 rows), which players write: its box doesn't break lines
            words.extend((0x7100383F, 0x7A450840))  # cmp w1, #14; ccmp w2, #5, #0, eq
            branch(0x54000000)                      # b.eq orig
        branch(0xB4000000)                          # cbz x0, orig
        words.append(0xB9401009)                    # ldr w9, [x0, #0x10] (length)
        branch(0x34000009)                          # cbz w9, orig
        words.extend((0x9100500A, 0x7840254B, 0x71400D7F))  # add x10, x0, #0x14; loop: ldrh w11, [x10], #2; cmp w11, #0x3000
        branch(0x54000002)                          # b.hs orig
        words.extend((0x71000529, 0x54FFFF81))      # subs w9, w9, #1; b.ne loop
        latin()
        for i in to_orig:
            words[i] |= (len(words) - i) << 5
        words.append(old)                           # orig: the instruction the hook replaced
        words.append(a_branch(pc(), fn + 4, False))
        return at

    def over():
        words.extend((
            0x390000DF, 0xB9401009,              # strb wzr, [x6] (over = false); ldr w9, [x0, #0x10]
            0x1B027C2A, 0x531F794A, 0x6B0A013F,  # mul w10, w1, w2; lsl w10, w10, #1; cmp w9, w10
            0x54000048, A_RET,                   # b.hi +8; ret
            a_movz_w(9, 1), 0x390000C9,          # strb w9, [x6] (over = true)
            0xA9BE7BFD, 0x910003FD,              # stp x29, x30, [sp, #-0x20]!; mov x29, sp
            a_str_x(4, 31, 0x10), a_mov_wzr(1), 0x51000D42, a_mov_x(3, 31)))  # sub w2, w10, #3
        words.append(a_branch(pc(), SUBSTRING, True))
        words.extend((a_ldr_x(1, 31, 0x10), a_mov_x(2, 31), 0xA8C27BFD))  # ldp x29, x30, [sp], #0x20
        words.append(a_branch(pc(), CONCAT, False))
    new_line = entry(INSERT_NEW_LINE, INSERT_NEW_LINE_OLD, False, lambda: words.append(A_RET))
    over_at = entry(MOLDING_OVER_STRING, MOLDING_OVER_OLD, False, over)
    molding = entry(MOLDING_STRING, MOLDING_OLD, True, lambda: words.append(A_RET))
    return b"".join(struct.pack("<I", x) for x in words), new_line, over_at, molding


def japan_date_time() -> bytes:
    """The DateTime of Unix time x0 in Japan (UTC+9, no daylight saving): ticks = (x0 + seconds from year 1 to 1970 +
    9 h) * 10^7. Only touches x0 and x8."""
    offset, per_second = 62135596800 + 9 * 3600, 10_000_000
    return struct.pack("<8I",
                       a_movz_x(8, offset & 0xFFFF), a_movk_x(8, offset >> 16 & 0xFFFF, 16), a_movk_x(8, offset >> 32, 32),
                       a_add_x(0, 0, 8),
                       a_movz_x(8, per_second & 0xFFFF), a_movk_x(8, per_second >> 16, 16),
                       a_mul_x(0, 0, 8),
                       A_RET)


def menu_cave():
    """Code run at the end of HeaderMenuPopupTask's static constructor: two more MenuData in the
    (now 13-long) s_MenuDataArray. Registers as at CCTOR_HOOK: x19 the array, x23/x24 the
    UIMenuHeaderFilePathUtility / MenuData type-info slots, x21 HeaderMenuPopupTask's (kept); x20 and
    x22 are free. Icon paths are ASSET_DATA_BASE_PATH ('ui/common/header', static +0x8) plus a literal
    the prologue already initialized; ui/common gets matching container entries (barcarolle prepare)."""
    words = []

    def emit(w):
        words.append(w)

    def pc():
        return CAVE + 4 * len(words)

    def entry(lit, ui_str, transition, target, option, index):
        emit(a_adrp(pc(), 22, lit[0]))
        emit(a_ldr_x(22, 22, lit[1]))
        emit(a_ldr_x(8, 23, 0))         # ldr x8, [x23]       UIMenuHeaderFilePathUtility class
        emit(a_ldr_x(1, 22, 0))         # ldr x1, [x22]       the literal
        emit(a_mov_x(2, 31))            # mov x2, xzr
        emit(a_ldr_x(8, 8, 0xB8))       # static fields
        emit(a_ldr_x(0, 8, 0x8))        # ASSET_DATA_BASE_PATH
        emit(a_branch(pc(), CONCAT, True))
        emit(a_mov_x(22, 0))            # x22 = icon path
        emit(a_ldr_x(0, 24, 0))         # MenuData class
        emit(a_branch(pc(), OBJECT_NEW, True))
        emit(a_mov_x(20, 0))
        emit(a_movz_w(8, 0x2AF9))       # click SE, as every entry
        emit(a_str_x(31, 31, 0x10))     # str xzr, [sp, #0x10]  (method info)
        emit(a_str_w(8, 31, 8))         # str w8, [sp, #8]      (SE)
        emit(a_str_x(31, 31, 0))        # str xzr, [sp]         (optionParam)
        emit(a_movz_w(1, ui_str))
        emit(a_movz_w(2, 1))            # ButtonType.MButton
        emit(a_mov_x(3, 22))
        emit(a_mov_x(4, 31))            # no lock icon
        emit(a_movz_w(5, transition) if transition else a_mov_wzr(5))
        emit(a_movz_w(6, target))
        emit(a_movz_w(7, option) if option else a_mov_wzr(7))
        emit(a_branch(pc(), MENUDATA_CTOR, True))
        emit(a_mov_x(0, 19))
        emit(a_str_x_pre(20, 0, 0x20 + 8 * index))   # array element `index`
        emit(a_mov_x(1, 20))
        emit(a_branch(pc(), WRITE_BARRIER, True))

    # 11: transfer code issue (HEADER_MENU_PASSING_CODE 174, TransitionType.Popup, PopupId.PassingCode):
    #     HeaderMenuPopupTask.updateFrame already opens PassingCodePopupTask for it.
    entry(STR_MENU_M_HELP, 174, 1, 1, 0, 11)
    # 12: back to the title (BUTTON_CAPTION_TO_TITLE 47, TransitionType.Scene, SceneId.Title, mode 1 =
    #     the mode MultipleLoginInterruptScene uses for its own return to the title).
    entry(STR_MENU_M_PROFILE, 47, 0, 2, 1, 12)
    emit(a_ldr_x(8, 21, 0))             # the instruction CCTOR_HOOK replaced
    emit(a_branch(pc(), CCTOR_HOOK + 4, False))
    return b"".join(struct.pack("<I", w) for w in words)


def lib_extras_1230(b: bytearray, skip_battles: bool = False):
    """v1.23.0 only: the title screen's transfer button, transfer codes over HTTP, two header menu entries, and (only with
    --skip-tutorial-battles) the tutorial without its two training battles."""
    def put(off, old, new, what):
        if bytes(b[off:off + len(old)]) != old:
            raise PatchError(f"{LIB} @{off:#x} ({what}): expected {old.hex()} got {bytes(b[off:off + len(old)]).hex()}")
        b[off:off + len(new)] = new
    w = lambda x: struct.pack("<I", x)  # noqa: E731
    # TitleMainView.initialize hides AccountLinkageButton (アカウント連携) unconditionally; its click
    # handler (TitleScene.checkButton -> UITitleConfirmTransferCodeTask) is intact.
    put(TITLE_LINKAGE, w(a_mov_wzr(2)), w(a_movz_w(2, 1)), "title transfer button shown")
    # The tutorial battles need bundles the device never cached (ui/tutorial/tutorial_mask_00-02, guide
    # adventures 1-6); barcarolle prepare builds stand-ins. Without them (--skip-tutorial-battles), once
    # the battle step's progress update is done, leave for the tutorial adventure scene at once: its
    # resume path (completed 200 / 400 -> the next story) plays the following prologue scene.
    if skip_battles:
        put(TUTORIAL_BATTLE, w(a_branch(TUTORIAL_BATTLE, 0x1E03448, True)),
            w(a_branch(TUTORIAL_BATTLE, TUTORIAL_BATTLE_EXIT, False)), "tutorial battles skipped")
    # The server stores the prologue's last update (600) as 10000, so the step-700 mission guide (never
    # cached) never starts. But _nextTutorialStep had already switched on the step-change "no tap" mask for
    # step 700, and only turns it off when the client itself completes the tutorial: home stayed untappable.
    # Where the manager reloads completed == 10000 from the server it sends an AppsFlyer event (dead
    # offline); call setStepChangeNotTapTutorialUIMaskViewEnable(this, false) there instead.
    put(TUTORIAL_DONE_EVENT,
        w(a_movz_w(0, 10000)) + w(a_movz_w(1, 1)) + w(a_mov_x(2, 31)) + w(a_branch(TUTORIAL_DONE_EVENT + 12, APPSFLYER_TUTORIAL, True)),
        w(a_mov_x(0, 19)) + w(a_mov_wzr(1)) + w(a_mov_x(2, 31)) + w(a_branch(TUTORIAL_DONE_EVENT + 12, NOT_TAP_ENABLE, True)),
        "tutorial no-tap mask off when the server completes the tutorial")
    # The manager is a singleton task that outlives an account: after the title's delete-data (owner reset)
    # in the same app session, TutorialAdventureScene's createTask returned the old manager, still at
    # completed 10000, and the new guest went home without the prologue. When the existing manager's
    # tutorial is over, run initialize() on it again (it reloads the new account's record); mid-tutorial
    # (scene 44 between the battles) it is returned untouched, as before.
    # ldrb w9,[x0,#0x133]; tbz w9,#1,ret; ldr w9,[x0,#0xe0]; cbnz w9,ret; bl class_init; ldr x8,[x21];
    # ldr x8,[x8,#0xb8]; ldr x8,[x8]; b ret
    want_old = bytes.fromhex("09cc4439e905083609e040b9a90500356946ae97a80240f9085d40f9080140f928000014")
    pc = TUTORIAL_CREATE_EXISTING
    new = (w(0xB9400000 | (0x28 // 4) << 10 | 8 << 5 | 9)                     # ldr w9, [x8, #0x28] (completed)
           + w(a_movz_w(10, 10000)) + w(0x6B0A013F)                            # mov w10, #10000; cmp w9, w10
           + w(0x54000000 | (((TUTORIAL_CREATE_RET - (pc + 12)) >> 2) & 0x7FFFF) << 5 | 1)  # b.ne ret
           + w(a_mov_x(19, 8)) + w(a_mov_x(0, 8))                              # x19 = x0 = manager
           + w(a_branch(pc + 24, TUTORIAL_INITIALIZE, True))                   # bl initialize
           + w(a_mov_x(8, 19)) + w(a_branch(pc + 32, TUTORIAL_CREATE_RET, False)))  # return it
    put(TUTORIAL_CREATE_EXISTING, want_old, new, "tutorial manager reloaded for a new account")
    # Transfer codes on a DMM client: TransferCodeIssueTask and TransferCodeVerifyTask pick their
    # authentication from isDmmEnvironment(current platform), and DMM (1) sends the request through the
    # DMM SDK's proxy, which fails offline before anything reaches the server (通信エラー after the title's
    # confirmation popup). Answer "not DMM" there, as a Google build would: issue then goes as Guest,
    # verify as None, and verify's success handler switches the device to Guest (not DMM) sign-in.
    for site, what in ((TRANSFER_ISSUE_DMM, "transfer code issue over HTTP"),
                       (TRANSFER_VERIFY_DMM, "transfer code verify over HTTP")):
        put(site, w(a_branch(site, IS_DMM_ENV, True)), w(a_mov_wzr(0)), what)
    # ScrollRect.LateUpdate divides by the frame time (Unity guards this in later versions): dragging during a frame of
    # 0 s made the scroll position NaN, and the list stayed blank until its screen was opened again. The frame time is now
    # at least 1/1024 s; Vector2.zero is stored directly to make room.
    pc = SCROLL_LATE_UPDATE
    put(pc,
        w(a_mov_x(0, 31)) + w(a_branch(pc + 4, UNSCALED_DELTA_TIME, True)) + w(a_mov_x(0, 31)) + w(0xFD0003E0)
        + w(a_branch(pc + 16, VECTOR2_ZERO, True)) + w(0x2D3307A0),  # str d0, [sp]; bl; stp s0, s1, [x29, #-0x68]
        w(a_branch(pc, UNSCALED_DELTA_TIME, True))
        + w(0x52A75008)   # mov w8, #0x3a800000 (1/1024)
        + w(0x1E270101)   # fmov s1, w8
        + w(0x1E214800)   # fmax s0, s0, s1
        + w(0xFD0003E0)   # str d0, [sp]
        + w(0xF81983BF),  # stur xzr, [x29, #-0x68]
        "scroll lists survive a frame of 0 s")
    put(CCTOR_ARRAY_LEN, w(a_movz_w(1, 11)), w(a_movz_w(1, 13)), "menu array 11 -> 13")
    code = menu_cave()
    put(CAVE, bytes(len(code)), code, "menu code")
    put(CCTOR_HOOK, w(a_ldr_x(8, 21, 0)), w(a_branch(CCTOR_HOOK, CAVE, False)), "menu hook")
    # The server's day, week and month change at 05:00 in Japan; the client used 05:00 in the device's time zone, so
    # outside Japan an open game offered missions the server had already reset (E41002). Displayed times stay local.
    jst, jst_code = CAVE + len(code), japan_date_time()
    put(jst, bytes(len(jst_code)), jst_code, "Japan time code")
    for site in DAY_BORDERS:
        put(site, w(a_branch(site, MAKE_LOCAL_DATE_TIME, True)), w(a_branch(site, jst, True)), "day border in Japan time")
    wrap_at = jst + len(jst_code)
    wrap, new_line, over, molding = word_wrap(wrap_at)
    put(wrap_at, bytes(len(wrap)), wrap, "word wrap code")
    for fn, to, old in ((INSERT_NEW_LINE, new_line, INSERT_NEW_LINE_OLD), (MOLDING_OVER_STRING, over, MOLDING_OVER_OLD),
                        (MOLDING_STRING, molding, MOLDING_OLD)):
        put(fn, w(old), w(a_branch(fn, to, False)), "texts without Japanese letters broken between words")
    # Grow the first PT_LOAD (R-X, file offset = vaddr) over the code; the next segment starts at
    # file 0x28F2C60 / vaddr 0x28F3C60, so nothing overlaps.
    phoff, = struct.unpack_from("<Q", b, 0x20)
    p_type, _, p_off, p_vaddr, _, p_filesz, p_memsz = struct.unpack_from("<IIQQQQQ", b, phoff)
    end = wrap_at + len(wrap)
    if (p_type, p_off, p_vaddr, p_filesz, p_memsz) != (1, 0, 0, 0x28F2444, 0x28F2444):
        raise PatchError(f"{LIB}: first PT_LOAD is not the expected one")
    nxt_off, = struct.unpack_from("<Q", b, phoff + 56 + 8)
    if end > nxt_off:
        raise PatchError("added code overruns the next segment")
    struct.pack_into("<QQ", b, phoff + 32, end, end)


def use_profile(zf: zipfile.ZipFile, patched: bool = False) -> str:
    """Selects the PROFILES entry whose original (or, if patched, replacement) bytes match."""
    global LIB_OFF, DEX_PATCHES, PROFILE
    lib, dex = zf.read(LIB), zf.read(DEX)
    for name, (lib_off, patches) in PROFILES.items():
        want = LIB_NEW if patched else LIB_OLD
        if lib[lib_off:lib_off + 4] != want:
            continue
        if all(dex[o:o + len(bytes.fromhex(x))] == bytes.fromhex(x)
               for o, old, new, _ in patches for x in [new if patched else old]):
            LIB_OFF, DEX_PATCHES, PROFILE = lib_off, patches, name
            print(f"  client profile: v{name}")
            return name
    raise PatchError("unknown APK build: no PROFILES entry matches its libil2cpp.so / classes.dex")

V2_BLOCK_ID = 0x7109871A
SIG_RSA_PKCS1_SHA256 = 0x0103
APK_SIG_MAGIC = b"APK Sig Block 42"


class PatchError(Exception):
    pass


# ---------------------------------------------------------------------------- patches

def patch_lib(data: bytes, skip_battles: bool = False) -> bytes:
    cur = data[LIB_OFF:LIB_OFF + 4]
    if cur != LIB_OLD:
        raise PatchError(f"{LIB} @{LIB_OFF:#x}: expected {LIB_OLD.hex()} got {cur.hex()}")
    b = bytearray(data)
    b[LIB_OFF:LIB_OFF + 4] = LIB_NEW
    if PROFILE == "1.23.0":
        lib_extras_1230(b, skip_battles)
    return bytes(b)


def metadata_literal_table(d: bytes):
    magic, ver, sl_off, sl_size, sld_off, sld_size = struct.unpack_from("<Ii4i", d, 0)
    if magic != 0xFAB11BAF:
        raise PatchError(f"{META}: bad magic {magic:#x}")
    if ver != 27:
        raise PatchError(f"{META}: expected metadata v27, got {ver}")
    return sl_off, sl_size // 8, sld_off, sld_size


def find_literals(d: bytes, value: bytes):
    sl_off, n, sld_off, _ = metadata_literal_table(d)
    hits = []
    for i in range(n):
        ln, di = struct.unpack_from("<Ii", d, sl_off + i * 8)
        if d[sld_off + di:sld_off + di + ln] == value:
            hits.append((i, sl_off + i * 8, sld_off + di, ln))
    return hits


def patch_metadata(data: bytes, root: bytes) -> bytes:
    hits = find_literals(data, META_OLD)
    if len(hits) != 1:
        raise PatchError(f"{META}: expected exactly 1 literal {META_OLD!r}, found {len(hits)}")
    if data.count(META_OLD) != 1:
        raise PatchError(f"{META}: {META_OLD!r} occurs {data.count(META_OLD)} times in the raw file")
    idx, entry_off, str_off, ln = hits[0]
    if len(root) > ln:
        raise PatchError(f"new root is {len(root)} bytes; at most {ln} fit in place")
    # No other literal may share these bytes (we zero the unused tail).
    sl_off, n, sld_off, _ = metadata_literal_table(data)
    for j in range(n):
        l2, d2 = struct.unpack_from("<Ii", data, sl_off + j * 8)
        if j != idx and sld_off + d2 < str_off + ln and sld_off + d2 + l2 > str_off:
            raise PatchError(f"{META}: literal #{j} overlaps the root literal #{idx}")
    b = bytearray(data)
    b[str_off:str_off + ln] = root + b"\0" * (ln - len(root))
    struct.pack_into("<I", b, entry_off, len(root))
    return bytes(b)


def axml_find_attr(d: bytes, element: str, attr: str):
    """Yield (file offset of Res_value.data, dataType, data) for element/attr in binary XML."""
    if struct.unpack_from("<HH", d, 0) != (0x0003, 8):
        raise PatchError(f"{MANIFEST}: not binary XML")
    off, S = 8, []
    while off < len(d):
        t, hsz, csz = struct.unpack_from("<HHI", d, off)
        if t == 0x0001:
            S = axml_strings(d, off)
        elif t == 0x0102:
            _ns, name, aoff, asz, acnt = struct.unpack_from("<iiHHH", d, off + 16)
            if S[name] == element:
                for i in range(acnt):
                    a = off + 16 + aoff + i * asz
                    _ans, an, _raw, _vsz, _res0, dt, dv = struct.unpack_from("<iiiHBBI", d, a)
                    if S[an] == attr:
                        yield a + 16, dt, dv
        off += csz


def axml_texts(d: bytes):
    """File offsets of every text node's string index (ResXMLTree_cdataExt.data)."""
    if struct.unpack_from("<H", d, 0)[0] != 0x0003:
        raise PatchError(f"{NSC}: not binary XML")
    out, off = [], 8
    while off + 8 <= len(d):
        t, _hsz, csz = struct.unpack_from("<HHI", d, off)
        if csz < 8 or off + csz > len(d):
            raise PatchError(f"{NSC}: bad chunk size at {off:#x}")
        if t == 0x0104 and csz >= 20:
            out.append(off + 16)
        off += csz
    return out


def axml_append_string(d: bytes, s: str):
    """Append s to the string pool after the header; return (new file, index of s)."""
    off = 8
    if off + 28 > len(d) or struct.unpack_from("<H", d, off)[0] != 0x0001:
        raise PatchError(f"{NSC}: no string pool after the header")
    hsz, csz, n, styles, flags, so = struct.unpack_from("<HIIIII", d, off + 2)
    if styles:
        raise PatchError(f"{NSC}: string pool has styles")
    if flags & 0x100:  # UTF-8: UTF-16 length, byte length, bytes, NUL
        b = s.encode("utf-8")
        if len(s) > 0x7f or len(b) > 0x7f:
            raise PatchError(f"{NSC}: string too long")
        enc = bytes([len(s), len(b)]) + b + b"\0"
    else:
        enc = struct.pack("<H", len(s)) + s.encode("utf-16-le") + b"\0\0"
    data = d[off + so:off + csz]
    pool = bytearray(d[off:off + hsz] + d[off + hsz:off + hsz + 4 * n] + struct.pack("<I", len(data)) + data + enc)
    while len(pool) % 4:
        pool.append(0)
    struct.pack_into("<I", pool, 4, len(pool))
    struct.pack_into("<I", pool, 8, n + 1)
    struct.pack_into("<I", pool, 20, so + 4)
    out = bytearray(d[:off] + pool + d[off + csz:])
    struct.pack_into("<I", out, 4, len(out))
    return bytes(out), n


def nsc_hosts(d: bytes):
    S = axml_strings(d, 8)
    return [S[struct.unpack_from("<I", d, p)[0]] for p in axml_texts(d)]


def patch_nsc(data: bytes, host: str) -> bytes:
    if not host or len(host) > 0x7f or any(c in host for c in "/:[] "):
        raise PatchError(f"{NSC}: {host!r} is not a host name or IPv4 address")
    second = "127.0.0.1" if host == "localhost" else "localhost"
    if tuple(nsc_hosts(data)) != NSC_DOMAINS:
        raise PatchError(f"{NSC}: expected the domains {NSC_DOMAINS}, found {nsc_hosts(data)}")
    b, k1 = axml_append_string(data, host)
    b, k2 = axml_append_string(b, second)
    texts = axml_texts(b)
    b = bytearray(b)
    struct.pack_into("<I", b, texts[0], k1)
    struct.pack_into("<I", b, texts[1], k2)
    return bytes(b)


def root_host(root: str) -> str:
    from urllib.parse import urlsplit
    return urlsplit(root).hostname or ""


def dex_check_header(d: bytes, what: str):
    if d[:4] != b"dex\n":
        raise PatchError(f"{what}: not a dex file")
    if struct.unpack_from("<I", d, 32)[0] != len(d):
        raise PatchError(f"{what}: file_size field disagrees")
    if d[12:32] != hashlib.sha1(d[32:]).digest():
        raise PatchError(f"{what}: SHA-1 signature mismatch")
    if struct.unpack_from("<I", d, 8)[0] != zlib.adler32(d[12:]) & 0xFFFFFFFF:
        raise PatchError(f"{what}: Adler-32 checksum mismatch")


def patch_dex(data: bytes) -> bytes:
    dex_check_header(data, f"original {DEX}")
    b = bytearray(data)
    for off, old, new, what in DEX_PATCHES:
        old, new = bytes.fromhex(old), bytes.fromhex(new)
        assert len(old) == len(new)
        if b[off:off + len(old)] != old:
            raise PatchError(f"{DEX} @{off:#x} ({what}): expected {old.hex()} got {b[off:off + len(old)].hex()}")
        b[off:off + len(new)] = new
    b[12:32] = hashlib.sha1(bytes(b[32:])).digest()
    struct.pack_into("<I", b, 8, zlib.adler32(bytes(b[12:])) & 0xFFFFFFFF)
    dex_check_header(bytes(b), f"patched {DEX}")
    return bytes(b)


# ---------------------------------------------------------------------------- zip I/O

def is_signature_file(name: str) -> bool:
    if not name.startswith("META-INF/") or "/" in name[9:]:
        return False
    base = name[9:].upper()
    return (base == "MANIFEST.MF" or base.startswith("SIG-")
            or base.endswith((".SF", ".RSA", ".DSA", ".EC")))


def raw_entry(f, info: zipfile.ZipInfo) -> bytes:
    f.seek(info.header_offset)
    hdr = f.read(30)
    if hdr[:4] != b"PK\x03\x04":
        raise PatchError(f"bad local header for {info.filename}")
    fnlen, exlen = struct.unpack_from("<HH", hdr, 26)
    f.seek(info.header_offset + 30 + fnlen + exlen)
    return f.read(info.compress_size)


def deflate(data: bytes) -> bytes:
    c = zlib.compressobj(9, zlib.DEFLATED, -15)
    return c.compress(data) + c.flush()


def dos_datetime(dt):
    y, mo, d, h, mi, s = dt
    return (h << 11) | (mi << 5) | (s // 2), ((y - 1980) << 9) | (mo << 5) | d


class Entry:
    def __init__(self, info, raw, data, method):
        self.info, self.raw, self.data, self.method = info, raw, data, method


def write_zip(entries) -> bytes:
    out, central = bytearray(), bytearray()
    for e in entries:
        i = e.info
        name = i.filename.encode("utf-8" if i.flag_bits & 0x800 else "cp437")
        flags = i.flag_bits & ~0x0008  # sizes/CRC go in the local header, no data descriptor
        dtime, ddate = dos_datetime(i.date_time)
        crc = zlib.crc32(e.data) & 0xFFFFFFFF
        extra = b""
        if e.method == zipfile.ZIP_STORED:
            align = 4096 if i.filename.endswith(".so") else 4
            data_off = len(out) + 30 + len(name)
            if data_off % align:
                elen = 6
                while (data_off + elen) % align:
                    elen += 1
                # Same alignment extra field apksigner/zipalign -p emit (header id 0xD935).
                extra = struct.pack("<HHH", 0xD935, elen - 4, align) + b"\0" * (elen - 6)
        local_off = len(out)
        out += struct.pack("<IHHHHHIIIHH", 0x04034B50, i.extract_version, flags, e.method,
                           dtime, ddate, crc, len(e.raw), len(e.data), len(name), len(extra))
        out += name + extra + e.raw
        central += struct.pack("<IBBHHHHHIIIHHHHHII", 0x02014B50, i.create_version, i.create_system,
                               i.extract_version, flags, e.method, dtime, ddate, crc, len(e.raw),
                               len(e.data), len(name), 0, 0, 0, i.internal_attr, i.external_attr,
                               local_off)
        central += name
    cd_off = len(out)
    out += central
    out += struct.pack("<IHHHHIIH", 0x06054B50, 0, 0, len(entries), len(entries), len(central), cd_off, 0)
    return bytes(out)


def find_eocd(apk: bytes):
    pos = apk.rfind(b"PK\x05\x06", max(0, len(apk) - 65557))
    if pos < 0:
        raise PatchError("no EOCD")
    cd_size, cd_off = struct.unpack_from("<II", apk, pos + 12)
    return pos, cd_off, cd_size


# ---------------------------------------------------------------------------- signing

def ensure_key(keydir: str):
    key, cert = os.path.join(keydir, "key.pem"), os.path.join(keydir, "cert.pem")
    if not (os.path.exists(key) and os.path.exists(cert)):
        os.makedirs(keydir, exist_ok=True)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-sha256",
                        "-days", "10950", "-subj", "/CN=barcarolle-rev debug key",
                        "-keyout", key, "-out", cert], check=True, capture_output=True)
        os.chmod(key, 0o600)
        print(f"created signing key in {keydir}")
    cert_der = subprocess.run(["openssl", "x509", "-in", cert, "-outform", "DER"],
                              check=True, capture_output=True).stdout
    spki_pem = subprocess.run(["openssl", "x509", "-in", cert, "-pubkey", "-noout"],
                              check=True, capture_output=True).stdout
    spki = base64.b64decode(b"".join(l for l in spki_pem.splitlines() if not l.startswith(b"-----")))
    return key, cert, cert_der, spki


def mf_line(s: str) -> bytes:
    """Manifest line wrapped at 72 bytes, continuation lines start with one space."""
    b = s.encode("utf-8")
    out, first = [], True
    while b:
        n = 72 if first else 71
        if len(b) > n:
            while n > 0 and (b[n] & 0xC0) == 0x80:  # don't split a UTF-8 sequence
                n -= 1
        out.append((b"" if first else b" ") + b[:n])
        b, first = b[n:], False
    return b"\r\n".join(out) + b"\r\n"


def b64sha256(b: bytes) -> str:
    return base64.b64encode(hashlib.sha256(b).digest()).decode()


def v1_files(entries, key, cert):
    """Build META-INF/MANIFEST.MF, CERT.SF, CERT.RSA (JAR signing, SHA-256)."""
    head = b"Manifest-Version: 1.0\r\nCreated-By: barcarolle-rev patch_client\r\n\r\n"
    sections = []
    for e in entries:
        if e.info.filename.endswith("/"):
            continue
        sec = mf_line("Name: " + e.info.filename) + mf_line("SHA-256-Digest: " + b64sha256(e.data)) + b"\r\n"
        sections.append((e.info.filename, sec))
    mf = head + b"".join(s for _, s in sections)
    sf = (b"Signature-Version: 1.0\r\nCreated-By: barcarolle-rev patch_client\r\n"
          + mf_line("SHA-256-Digest-Manifest: " + b64sha256(mf))
          + mf_line("SHA-256-Digest-Manifest-Main-Attributes: " + b64sha256(head))
          + b"X-Android-APK-Signed: 2\r\n\r\n")
    for name, sec in sections:
        sf += mf_line("Name: " + name) + mf_line("SHA-256-Digest: " + b64sha256(sec)) + b"\r\n"
    with tempfile.TemporaryDirectory() as td:
        p = os.path.join(td, "CERT.SF")
        open(p, "wb").write(sf)
        rsa = subprocess.run(["openssl", "cms", "-sign", "-binary", "-noattr", "-outform", "DER",
                              "-md", "sha256", "-signer", cert, "-inkey", key, "-in", p],
                             check=True, capture_output=True).stdout
    return mf, sf, rsa


def lp(b: bytes) -> bytes:
    return struct.pack("<I", len(b)) + b


def v2_content_digest(apk: bytes, cd_off: int, cd_end: int, eocd_pos: int, sig_block_off: int) -> bytes:
    eocd = bytearray(apk[eocd_pos:])
    struct.pack_into("<I", eocd, 16, sig_block_off)
    chunks = []
    for sec in (apk[:sig_block_off], apk[cd_off:cd_end], bytes(eocd)):
        for i in range(0, len(sec), 1 << 20):
            c = sec[i:i + (1 << 20)]
            chunks.append(hashlib.sha256(b"\xa5" + struct.pack("<I", len(c)) + c).digest())
    return hashlib.sha256(b"\x5a" + struct.pack("<I", len(chunks)) + b"".join(chunks)).digest()


def v2_sign(apk: bytes, key_path: str, cert_der: bytes, spki: bytes) -> bytes:
    eocd_pos, cd_off, cd_size = find_eocd(apk)
    digest = v2_content_digest(apk, cd_off, cd_off + cd_size, eocd_pos, cd_off)
    signed_data = (lp(lp(struct.pack("<I", SIG_RSA_PKCS1_SHA256) + lp(digest)))
                   + lp(lp(cert_der)) + lp(b""))
    key = RSA.import_key(open(key_path, "rb").read())
    sig = pkcs1_15.new(key).sign(SHA256.new(signed_data))
    signer = lp(signed_data) + lp(lp(struct.pack("<I", SIG_RSA_PKCS1_SHA256) + lp(sig))) + lp(spki)
    value = lp(lp(signer))
    pair = struct.pack("<QI", 4 + len(value), V2_BLOCK_ID) + value
    size = len(pair) + 8 + 16
    block = struct.pack("<Q", size) + pair + struct.pack("<Q", size) + APK_SIG_MAGIC
    eocd = bytearray(apk[eocd_pos:])
    struct.pack_into("<I", eocd, 16, cd_off + len(block))
    return apk[:cd_off] + block + apk[cd_off:eocd_pos] + bytes(eocd)


def v2_verify(apk: bytes):
    """Independent re-parse of the v2 block; returns the signer certificate DER."""
    eocd_pos, cd_off, cd_size = find_eocd(apk)
    if apk[cd_off - 16:cd_off] != APK_SIG_MAGIC:
        raise PatchError("v2: no APK Signing Block before the central directory")
    size = struct.unpack_from("<Q", apk, cd_off - 24)[0]
    blk = cd_off - size - 8
    if struct.unpack_from("<Q", apk, blk)[0] != size:
        raise PatchError("v2: signing block size fields disagree")
    p, end, v2 = blk + 8, cd_off - 24, None
    while p < end:
        ln, bid = struct.unpack_from("<QI", apk, p)
        if bid == V2_BLOCK_ID:
            v2 = apk[p + 12:p + 8 + ln]
        p += 8 + ln

    def take(b, o):
        n = struct.unpack_from("<I", b, o)[0]
        return b[o + 4:o + 4 + n], o + 4 + n

    if v2 is None:
        raise PatchError("v2: no v2 signature in block")
    signers, _ = take(v2, 0)
    signer, _ = take(signers, 0)
    signed_data, o = take(signer, 0)
    sigs, o = take(signer, o)
    spki, _ = take(signer, o)
    digests, o2 = take(signed_data, 0)
    certs, _ = take(signed_data, o2)
    d0, _ = take(digests, 0)
    algo = struct.unpack_from("<I", d0, 0)[0]
    digest, _ = take(d0, 4)
    s0, _ = take(sigs, 0)
    salgo = struct.unpack_from("<I", s0, 0)[0]
    sig, _ = take(s0, 4)
    cert, _ = take(certs, 0)
    if algo != SIG_RSA_PKCS1_SHA256 or salgo != SIG_RSA_PKCS1_SHA256:
        raise PatchError(f"v2: unexpected algorithms {algo:#x}/{salgo:#x}")
    pkcs1_15.new(RSA.import_key(spki)).verify(SHA256.new(signed_data), sig)
    if RSA.import_key(cert).publickey() != RSA.import_key(spki):
        raise PatchError("v2: certificate key differs from signer public key")
    want = v2_content_digest(apk, cd_off, cd_off + cd_size, eocd_pos, blk)
    if want != digest:
        raise PatchError("v2: content digest mismatch")
    return cert


# ---------------------------------------------------------------------------- build / verify

BOOT = "assets/bin/Data/boot.config"


def boot_build_date(data: bytes, root: str):
    """Returns (text before the value, old buildDate, text after, new buildDate)."""
    i = data.find(b"\nbuildDate=")
    if i < 0:
        raise PatchError(f"{BOOT}: no buildDate line")
    a = i + len(b"\nbuildDate=")
    b = data.index(b"\n", a)
    old = int(data[a:b])
    return data[:a], old, data[b:], old + 1 + zlib.crc32(root.encode("ascii"))


def patch_boot_config(data: bytes, root: str) -> bytes:
    pre, _, post, new = boot_build_date(data, root)
    return pre + str(new).encode() + post


UNITY = ("lib/arm64-v8a/libunity.so", "lib/armeabi-v7a/libunity.so")
UNITY_OPTION = b"xrsdk-pre-init-library\0"


def patch_unity(data: bytes) -> bytes:
    """Unity's own patcher changes the same byte (x to 8); 0xC0 can't come from another app's Java string."""
    if data.count(UNITY_OPTION) != 1:
        raise PatchError(f"libunity.so: {data.count(UNITY_OPTION)} copies of the option of CVE-2025-59489, expected 1")
    i = data.index(UNITY_OPTION)
    return data[:i] + b"\xc0" + data[i + 1:]


PATCHERS = {LIB: lambda d, a: patch_lib(d, a.skip_tutorial_battles),
            META: lambda d, a: patch_metadata(d, a.root.encode("ascii")),
            BOOT: lambda d, a: patch_boot_config(d, a.root),
            NSC: lambda d, a: patch_nsc(d, root_host(a.root)),
            DEX: lambda d, a: patch_dex(d),
            **{n: lambda d, a: patch_unity(d) for n in UNITY}}


def build(args):
    root = args.root
    if not root.startswith(("http://", "https://")) or root.endswith("/"):
        raise PatchError("--root must be like http://host:port (no trailing slash)")
    key, cert, cert_der, spki = ensure_key(args.key_dir)
    zin = zipfile.ZipFile(args.apk)
    names = [i.filename for i in zin.infolist()]
    if len(set(names)) != len(names):
        raise PatchError("duplicate zip entry names")
    for need in PATCHERS:
        if need not in names:
            raise PatchError(f"{need} not in APK")
    use_profile(zin)
    entries, sig_slots = [], []
    with open(args.apk, "rb") as f:
        for info in zin.infolist():
            if is_signature_file(info.filename):
                sig_slots.append(len(entries))
                print(f"  drop old signature file {info.filename}")
                continue
            if info.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED):
                raise PatchError(f"{info.filename}: unsupported method {info.compress_type}")
            raw = raw_entry(f, info)
            data = zin.read(info.filename)  # also checks the CRC
            if info.filename in PATCHERS:
                data = PATCHERS[info.filename](data, args)
                raw = deflate(data) if info.compress_type == zipfile.ZIP_DEFLATED else data
                print(f"  patched {info.filename}")
            entries.append(Entry(info, raw, data, info.compress_type))
    mf, sf, rsa = v1_files(entries, key, cert)
    pos = sig_slots[0] if sig_slots else 1
    ref = entries[0].info
    for name, blob in (("META-INF/MANIFEST.MF", mf), ("META-INF/CERT.SF", sf), ("META-INF/CERT.RSA", rsa)):
        zi = zipfile.ZipInfo(name, date_time=ref.date_time)
        zi.create_version, zi.create_system, zi.extract_version = ref.create_version, ref.create_system, 20
        zi.external_attr, zi.flag_bits = 0, 0
        entries.insert(pos, Entry(zi, deflate(blob), blob, zipfile.ZIP_DEFLATED))
        pos += 1
    apk = v2_sign(write_zip(entries), key, cert_der, spki)
    os.makedirs(os.path.dirname(os.path.abspath(args.out)), exist_ok=True)
    tmp = args.out + ".tmp"
    open(tmp, "wb").write(apk)
    os.replace(tmp, args.out)
    print(f"wrote {args.out} ({len(apk)} bytes), root {root}")
    verify(args.out, args.apk, root)


def diff_ranges(a: bytes, b: bytes):
    if len(a) != len(b):
        return [("size", len(a), len(b))]
    out, i, n = [], 0, len(a)
    while i < n:
        if a[i] != b[i]:
            j = i
            while j < n and a[j] != b[j]:
                j += 1
            out.append((i, j))
            i = j
        else:
            i += 1
    return out


def verify(path, orig_path, root=None):
    print(f"verifying {path}")
    apk = open(path, "rb").read()
    z, zo = zipfile.ZipFile(path), zipfile.ZipFile(orig_path)
    use_profile(zo)
    if z.testzip() is not None:
        raise PatchError("CRC error in output")
    new = {i.filename: i for i in z.infolist()}
    old = {i.filename: i for i in zo.infolist() if not is_signature_file(i.filename)}
    if set(new) - {"META-INF/MANIFEST.MF", "META-INF/CERT.SF", "META-INF/CERT.RSA"} != set(old):
        raise PatchError("entry list differs from the original")
    for n, oi in old.items():
        ni = new[n]
        if ni.compress_type != oi.compress_type:
            raise PatchError(f"{n}: compression method changed")
        if n not in PATCHERS and ni.CRC != oi.CRC:
            raise PatchError(f"{n}: content changed")
        if ni.compress_type == zipfile.ZIP_STORED:
            fnlen, exlen = struct.unpack_from("<HH", apk, ni.header_offset + 26)
            off = ni.header_offset + 30 + fnlen + exlen
            if off % (4096 if n.endswith(".so") else 4):
                raise PatchError(f"{n}: stored data at {off} is not aligned")
    print(f"  {len(old)} entries match the original (methods, CRCs); stored entries aligned")
    # Patched bytes: only the expected ranges may differ.
    d_lib = diff_ranges(zo.read(LIB), z.read(LIB))
    form = next((f for f, skip in (("", False), (", tutorial battles skipped", True))
                 if z.read(LIB) == patch_lib(zo.read(LIB), skip)), None)
    if form is None:
        raise PatchError(f"{LIB}: unexpected diff {d_lib}")
    print(f"  {LIB}: exactly the expected patches ({len(d_lib)} ranges; @{LIB_OFF:#x} now {LIB_NEW.hex(' ')}{form})")
    for n in UNITY:
        if z.read(n) != patch_unity(zo.read(n)):
            raise PatchError(f"{n}: the fix for CVE-2025-59489 is missing, or something else changed")
    print(f"  libunity.so ({len(UNITY)}): CVE-2025-59489 closed; no other bytes changed")
    bo, bn = zo.read(BOOT), z.read(BOOT)
    pre, old_date, post, _ = boot_build_date(bo, "")
    if not (bn.startswith(pre) and bn.endswith(post) and bn[len(pre):len(bn) - len(post)].isdigit()
            and int(bn[len(pre):len(bn) - len(post)]) != old_date):
        raise PatchError(f"{BOOT}: expected only buildDate changed")
    if root is not None and bn != patch_boot_config(bo, root):
        raise PatchError(f"{BOOT}: buildDate does not match root {root}")
    print(f"  {BOOT}: buildDate {old_date} -> {int(bn[len(pre):len(bn) - len(post)])} (Unity re-extracts the metadata)")
    mo, mn = zo.read(META), z.read(META)
    _, _, str_off, ln = find_literals(mo, META_OLD)[0]
    idx = find_literals(mo, META_OLD)[0][0]
    sl_off = metadata_literal_table(mn)[0]
    new_len, di = struct.unpack_from("<Ii", mn, sl_off + idx * 8)
    lit = mn[metadata_literal_table(mn)[2] + di:][:new_len]
    for a, b in diff_ranges(mo, mn):
        if not (sl_off + idx * 8 <= a and b <= sl_off + idx * 8 + 4) and not (str_off <= a and b <= str_off + ln):
            raise PatchError(f"{META}: unexpected diff {a:#x}-{b:#x}")
    if root is not None and lit != root.encode():
        raise PatchError(f"{META}: literal #{idx} is {lit!r}, expected {root!r}")
    print(f"  {META}: literal #{idx} = {lit.decode()!r} (len {new_len}); no other bytes changed")
    no, nn = zo.read(NSC), z.read(NSC)
    hosts = nsc_hosts(nn)
    if root is not None and hosts[:1] != [root_host(root)]:
        raise PatchError(f"{NSC}: cleartext allowed for {hosts}, expected the root's host {root_host(root)!r}")
    if nn != patch_nsc(no, hosts[0]):
        raise PatchError(f"{NSC}: not the expected patch (domains {hosts})")
    print(f"  {NSC}: cleartext HTTP only to {hosts[0]} and {hosts[1]} (was {', '.join(NSC_DOMAINS)}); no other change")
    do, dn = zo.read(DEX), z.read(DEX)
    dex_check_header(dn, f"output {DEX}")
    allowed = [(8, 32)] + [(off, off + len(bytes.fromhex(new))) for off, _, new, _ in DEX_PATCHES]
    for a, b in diff_ranges(do, dn):
        if not any(lo <= a and b <= hi for lo, hi in allowed):
            raise PatchError(f"{DEX}: unexpected diff {a:#x}-{b:#x}")
    for off, _, new, _ in DEX_PATCHES:
        if dn[off:off + len(bytes.fromhex(new))] != bytes.fromhex(new):
            raise PatchError(f"{DEX} @{off:#x}: patch not present")
    print(f"  {DEX}: {len(DEX_PATCHES)} DmmMainActivity patches present, header checksums valid; no other bytes changed")
    cert = v2_verify(apk)
    print(f"  v2 signature OK (cert sha256 {hashlib.sha256(cert).hexdigest()[:16]}...)")
    js = shutil.which("jarsigner")
    if js:
        # Not -strict: that rejects any self-signed certificate, which Android accepts.
        r = subprocess.run([js, "-verify", path], capture_output=True, text=True)
        out = r.stdout + r.stderr
        tail = out.strip().splitlines()
        ok = (r.returncode == 0 and "jar verified." in out
              and "unsigned entries" not in out and "not signed" not in out)
        print(f"  jarsigner (v1): {'OK' if ok else 'FAILED'}: {tail[0] if tail else ''}")
        if not ok:
            print("\n".join(tail))
            raise PatchError("v1 verification failed")
    print("all checks passed")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--apk", default=DEFAULT_APK, help="original APK, v1.23.0 or v1.0.5 (read only)")
    ap.add_argument("--root", default=DEFAULT_ROOT, help=f"server root URL (default {DEFAULT_ROOT})")
    ap.add_argument("--out", default=DEFAULT_OUT, help="patched APK path")
    ap.add_argument("--key-dir", default=DEFAULT_KEYDIR, help="where the throwaway signing key lives")
    ap.add_argument("--verify", metavar="APK", help="only verify an already patched APK")
    ap.add_argument("--skip-tutorial-battles", action="store_true",
                    help="v1.23.0: skip the prologue's two training battles (for a build without the "
                         "stand-in guide bundles from barcarolle prepare)")
    args = ap.parse_args()
    try:
        if args.verify:
            verify(args.verify, args.apk)
        else:
            if os.path.abspath(args.out) == os.path.abspath(args.apk):
                raise PatchError("refusing to overwrite the original APK")
            build(args)
    except PatchError as e:
        sys.exit(f"ERROR: {e}")


if __name__ == "__main__":
    main()
