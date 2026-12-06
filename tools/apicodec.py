"""Reference codec for the Grisaia Barcarolle X app API (client v1.0.5).

Reverse-engineered from App.AppApiClient (see notes/protocol.md). The Go server
should port this; keep this file as the executable spec.

Wire format (Text data format, the one the client requests by default):
  request : POST {root}/api/{Endpoint}   form fields  d=<payload>&h=<hash>
  response: Content-Type text/plain       body         d=<payload>&h=<hash>
            header X-Error-Code: 0 (u16; missing = 0xFFFF = failure)
  payload = urlsafe_b64('-','_', pad '.')(AES-256-CBC-PKCS7(msgpack(map), key, iv))
  hash    = hex(SHA-256(payload ascii))   (lowercase hex assumed)
  key/iv  = unpack(token48): key[i]=t[(13+3i)%32], iv[i]=t[32+(9+3i)%16]

Tokens:
  - unauthenticated calls (AuthenticationType None): DEFAULT_TOKEN below,
    for both directions.
  - OwnerStartup and authenticated calls: the owner's 48-byte cipherToken
    (issued by the server in the OwnerStartup response, field data.cipherToken).
"""
import base64
import hashlib
import sys
import urllib.parse

import msgpack
from Crypto.Cipher import AES

# App.AppApiClient.ńPsHFD6aa() (0xB288EC)
DEFAULT_TOKEN = bytes.fromhex(
    "0b3d7ea75fd501ad1d4a1d2013ac5e0cda27bf7aaaf43d227d3c56d2a8ae766c"
    "be3a4e065e422a61504861b4a79e80cd"
)


def unpack_token(token: bytes):
    """App.AppApiClient.ńmtjF8aMq (0xB29324)."""
    if len(token) != 48:
        raise ValueError("token must be 48 bytes")
    key = bytes(token[(13 + 3 * i) % 32] for i in range(32))
    iv = bytes(token[32 + (9 + 3 * i) % 16] for i in range(16))
    return key, iv


def _b64e(b: bytes) -> str:
    # GameFrame.CryptoUtility.encodeAtURLSafeBase64: alphabet '-' '_', padding '.'
    # (CryptoUtility..cctor sets URL_SAFE_BASE64_PADDING_CODE = 0x2E).
    return base64.urlsafe_b64encode(b).decode("ascii").replace("=", ".")


def _b64d(s: str) -> bytes:
    s = s.strip().replace(".", "=")
    return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))


def seal(obj, token: bytes):
    """msgpack map -> (d, h) strings."""
    key, iv = unpack_token(token)
    plain = msgpack.packb(obj, use_bin_type=True)
    pad = 16 - len(plain) % 16
    enc = AES.new(key, AES.MODE_CBC, iv).encrypt(plain + bytes([pad]) * pad)
    d = _b64e(enc)
    h = hashlib.sha256(d.encode("ascii")).hexdigest()
    return d, h


def open_(d: str, h: str, token: bytes, verify=True):
    """(d, h) strings -> python object."""
    if verify and hashlib.sha256(d.encode("ascii")).hexdigest() != h.lower():
        raise ValueError("hash mismatch")
    key, iv = unpack_token(token)
    p = AES.new(key, AES.MODE_CBC, iv).decrypt(_b64d(d))
    pad = p[-1]
    if not (1 <= pad <= 16 and p[-pad:] == bytes([pad]) * pad):
        raise ValueError("bad padding (wrong token?)")
    return msgpack.unpackb(p[:-pad], raw=False, strict_map_key=False)


def encode_form(d: str, h: str) -> str:
    return urllib.parse.urlencode({"d": d, "h": h})


def decode_form(body) -> tuple:
    if isinstance(body, bytes):
        body = body.decode("ascii")
    q = urllib.parse.parse_qs(body, keep_blank_values=True)
    return q["d"][0], q["h"][0]


def _selftest():
    req = {"platformType": 2, "ipAddress": "", "fetchPolicy": 0, "supportDataFormat": 1,
           "type": 2, "id": "app", "data": "a,b", "stamp": 1700000000}
    for tok in (DEFAULT_TOKEN, bytes(range(48))):
        d, h = seal(req, tok)
        assert open_(*decode_form(encode_form(d, h)), tok) == req
    print("apicodec self-test OK")


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "decode":
        # python3 apicodec.py decode '<form body>' [token-hex]
        tok = bytes.fromhex(sys.argv[3]) if len(sys.argv) > 3 else DEFAULT_TOKEN
        print(open_(*decode_form(sys.argv[2]), tok))
    else:
        _selftest()


# ---- asset bundles / caching -------------------------------------------------
ASSET_HASH_SALT = "riznqfd7sj5rtw8gvfbur4fysdferto834hvfnds8"  # AssetBundleDownloadUtility.HASH_SALT
ASSET_HASH_COUNT = 11                                         # AssetBundleDownloadUtility.HASH_COUNT
PLATFORM_NAME = "DmmAndroid"                                  # PlatformType 3 (hardcoded)


def make_sha256_hash(text: str, salt: str, loop: int = 1) -> str:
    """GameFrame.HashUtility.makeSha256Hash (0x1100A98)."""
    b = (text + salt).encode("utf-8")
    for i in range(loop):
        if i > 0:
            b = bytes(x ^ 0x2C for x in b)
        b = hashlib.sha256(b).digest()
    return b.hex()


def asset_bundle_file_path(bundle_name: str) -> str:
    """GameFrame.AssetBundleUtility.makeHashAssetBundleFilePath with the app's salt.
    'adventure/advbg/bg_adv_0009.assetbundle' -> 'adventure/advbg/<sha>.assetbundle'"""
    import posixpath
    d, f = posixpath.split(bundle_name)
    stem, ext = posixpath.splitext(f)
    h = make_sha256_hash(stem, ASSET_HASH_SALT, ASSET_HASH_COUNT) + ext
    return posixpath.join(d, h) if d else h


def asset_bundle_url(root: str, bundle_name: str, hash128: str) -> str:
    return f"{root}/AssetBundles/{PLATFORM_NAME}/{asset_bundle_file_path(bundle_name)}?param={hash128}"


def master_cache_token(master_data_type: int, version_code: int) -> str:
    """App.MasterDataDownloadUtility.makeCacheToken."""
    return f"{master_data_type}.{version_code}"
