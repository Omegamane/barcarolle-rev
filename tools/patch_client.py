"""Patch the Grisaia Barcarolle X APK (v1.23.0, or v1.0.5) to talk to our own server.

    PYTHONPATH=.pydeps python3 tools/patch_client.py [--root http://10.0.2.2:8080] [--out build/...apk]
    PYTHONPATH=.pydeps python3 tools/patch_client.py --verify build/barcarolle-x-patched.apk

Patches (see notes/protocol.md, "Client patches needed"); each one checks the original
bytes first and aborts on any mismatch. Offsets differ per build: PROFILES holds them, and the
profile whose original bytes match the input APK is used (offsets below are v1.0.5's):
  1. lib/arm64-v8a/libil2cpp.so @0xDF2218: mov w9,#1 -> mov w9,#2 (guest login, direct HTTP).
  2. global-metadata.dat: the one 'https://game.grisaia-barcarolle.jp' string literal -> --root.
  3. AndroidManifest.xml: <application networkSecurityConfig> 0x7f120002 -> 0x7f120000
     (app_network_security_config: base-config cleartextTrafficPermitted=true).
  4. classes.dex: skip the DMM SDK's online boot in com.dmm.asdk.api.ui.DmmMainActivity (the
     launcher activity). onCreate no longer starts InitializeEndpointsJob (DMM endpoint fetch ->
     store version check -> DMM login; offline it ends in the "通信環境をお確かめ..." dialog) or the
     Aiad ad-tracker boot, and calls complete() directly, which launches UnityPlayerProxyActivity.
     complete() no longer sends the DMM page-view ping. Dex SHA-1 and Adler-32 are recomputed.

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
NSC_OLD = 0x7F120002  # @xml/network_security_config (cleartext only for dmm.com / dmm.co.jp)
NSC_NEW = 0x7F120000  # @xml/app_network_security_config (base-config cleartext allowed)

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


def use_profile(zf: zipfile.ZipFile, patched: bool = False) -> str:
    """Selects the PROFILES entry whose original (or, if patched, replacement) bytes match."""
    global LIB_OFF, DEX_PATCHES
    lib, dex = zf.read(LIB), zf.read(DEX)
    for name, (lib_off, patches) in PROFILES.items():
        want = LIB_NEW if patched else LIB_OLD
        if lib[lib_off:lib_off + 4] != want:
            continue
        if all(dex[o:o + len(bytes.fromhex(x))] == bytes.fromhex(x)
               for o, old, new, _ in patches for x in [new if patched else old]):
            LIB_OFF, DEX_PATCHES = lib_off, patches
            print(f"  client profile: v{name}")
            return name
    raise PatchError("unknown APK build: no PROFILES entry matches its libil2cpp.so / classes.dex")

V2_BLOCK_ID = 0x7109871A
SIG_RSA_PKCS1_SHA256 = 0x0103
APK_SIG_MAGIC = b"APK Sig Block 42"


class PatchError(Exception):
    pass


# ---------------------------------------------------------------------------- patches

def patch_lib(data: bytes) -> bytes:
    cur = data[LIB_OFF:LIB_OFF + 4]
    if cur != LIB_OLD:
        raise PatchError(f"{LIB} @{LIB_OFF:#x}: expected {LIB_OLD.hex()} got {cur.hex()}")
    b = bytearray(data)
    b[LIB_OFF:LIB_OFF + 4] = LIB_NEW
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


def patch_manifest(data: bytes) -> bytes:
    hits = list(axml_find_attr(data, "application", "networkSecurityConfig"))
    if len(hits) != 1:
        raise PatchError(f"{MANIFEST}: expected 1 <application networkSecurityConfig>, found {len(hits)}")
    pos, dt, dv = hits[0]
    if dt != 0x01 or dv != NSC_OLD:
        raise PatchError(f"{MANIFEST}: networkSecurityConfig is type {dt:#x} value {dv:#x}, "
                         f"expected reference {NSC_OLD:#x}")
    b = bytearray(data)
    struct.pack_into("<I", b, pos, NSC_NEW)
    return bytes(b)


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

PATCHERS = {LIB: lambda d, a: patch_lib(d),
            META: lambda d, a: patch_metadata(d, a.root.encode("ascii")),
            MANIFEST: lambda d, a: patch_manifest(d),
            DEX: lambda d, a: patch_dex(d)}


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
    if d_lib != [(LIB_OFF, LIB_OFF + 1)] or z.read(LIB)[LIB_OFF:LIB_OFF + 4] != LIB_NEW:
        raise PatchError(f"{LIB}: unexpected diff {d_lib}")
    print(f"  {LIB}: only @{LIB_OFF:#x} differs, now {LIB_NEW.hex(' ')}")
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
    xo, xn = zo.read(MANIFEST), z.read(MANIFEST)
    (pos, dt, dv), = axml_find_attr(xn, "application", "networkSecurityConfig")
    dm = diff_ranges(xo, xn)
    if dv != NSC_NEW or not dm or any(not (pos <= a and b <= pos + 4) for a, b in dm):
        raise PatchError(f"{MANIFEST}: unexpected state value={dv:#x} diff={dm}")
    print(f"  {MANIFEST}: <application networkSecurityConfig> = @{dv:#010x}; no other bytes changed")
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
