"""Emit test vectors from tools/apicodec.py for the Go port (internal/apicodec/testdata/vectors.json).

    PYTHONPATH=.pydeps python3 tools/gen_codec_vectors.py

Objects are stored as their msgpack bytes (hex) so key order and int widths survive JSON.
"""
import hashlib
import json
import os
import sys

import msgpack

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import apicodec  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(REPO, "internal", "apicodec", "testdata", "vectors.json")

TOKENS = [apicodec.DEFAULT_TOKEN, bytes(range(48)), hashlib.sha384(b"barcarolle").digest()]

OBJECTS = [
    {},
    {"token": "00000000-1111-4222-8333-444444444444", "platformType": 3, "ipAddress": "",
     "fetchPolicy": 0, "supportDataFormat": 2},
    {"masterDataType": 114, "platformType": 3, "ipAddress": "127.0.0.1", "fetchPolicy": 1, "supportDataFormat": 1},
    {"platformType": 2, "ipAddress": "", "fetchPolicy": 0, "supportDataFormat": 1,
     "type": 2, "id": "app", "data": "a,b", "stamp": 1700000000},
    {"ints": [0, 1, 127, 128, 255, 256, 65535, 65536, 2**32 - 1, 2**32, 2**63 - 1, 2**64 - 1,
              -1, -32, -33, -128, -129, -32768, -32769, -2**31, -2**31 - 1, -2**63],
     "floats": [0.0, 1.5, -2.25, 1651129200.0, 1e300],
     "bools": [True, False, None],
     "strs": ["", "a" * 31, "b" * 32, "c" * 255, "d" * 256, "e" * 65536, "日本語テキスト"],
     "bins": [b"", b"\x00\x01", bytes(255), bytes(256), bytes(70000)],
     "arr16": list(range(16)), "arr_big": list(range(70000)),
     "map16": {f"k{i}": i for i in range(16)},
     "nested": {"data": {"cipherToken": "00" * 48, "records": [["a", "b"], [1, "x"], [2, "y"]]}},
     5: "int key"},
]


def main():
    out = {"seal": [], "hash": [], "asset_path": [], "b64": []}
    for ti, tok in enumerate(TOKENS):
        for oi, obj in enumerate(OBJECTS):
            if ti and oi == len(OBJECTS) - 1:  # the big object once is enough
                continue
            plain = msgpack.packb(obj, use_bin_type=True)
            d, h = apicodec.seal(obj, tok)
            assert apicodec.open_(d, h, tok) == obj
            out["seal"].append({"token": tok.hex(), "plain": plain.hex(), "d": d, "h": h})
    for text, salt, loop in [("", "", 1), ("abc", "", 1), ("abc", "salt", 2),
                             ("bg_adv_0009", apicodec.ASSET_HASH_SALT, apicodec.ASSET_HASH_COUNT),
                             ("日本", apicodec.ASSET_HASH_SALT, 3)]:
        out["hash"].append({"text": text, "salt": salt, "loop": loop,
                            "hex": apicodec.make_sha256_hash(text, salt, loop)})
    inv = json.load(open(os.path.join(REPO, "notes", "asset_inventory.json")))
    step = max(1, len(inv) // 40)
    for it in inv[::step] + [{"name": "global.assetbundle"}, {"name": "dmm/dgs.assetbundle"}]:
        p = apicodec.asset_bundle_file_path(it["name"])
        if "cdn_path" in it:
            assert p == it["cdn_path"]
        out["asset_path"].append({"name": it["name"], "path": p})
    for raw in [b"", b"f", b"fo", b"foo", b"\xfb\xff\xfe" * 7]:
        out["b64"].append({"raw": raw.hex(), "enc": apicodec._b64e(raw)})
    os.makedirs(os.path.dirname(OUT), exist_ok=True)
    json.dump(out, open(OUT, "w"), indent=0)
    print(f"wrote {OUT}: " + ", ".join(f"{k}={len(v)}" for k, v in out.items()))


if __name__ == "__main__":
    main()
