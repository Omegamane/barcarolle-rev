"""Decrypt Grisaia Barcarolle X master-data cache files (w.dgs.rel.mas/m!N) to JSON.

Usage: python3 decrypt_master.py <w.dgs.rel.mas dir> <out dir> [master_data_types.tsv]

Format (from App.WorkDataMap<T>.getToken/unpackToken, libil2cpp v1.0.5):
  AES-256-CBC/PKCS7, fixed key/IV derived from a 48-byte token.
  plaintext = 0x01 | msgpack metadata [structVersion, datasVersion]
                   | msgpack records array (row 0 = field names)
                   | msgpack bin(32) SHA-256 checksum
"""
import hashlib
import json
import os
import sys

import msgpack
from Crypto.Cipher import AES

TOKEN = bytes.fromhex(
    "4ffc8898ebf8fbe10c3d4a2f9153f41ba753ddfaa8de743b6e8774f77dd38c78"
    "1ad5968bb1552ee237f676c16c65a79a"
)


def unpack_token(t):
    key = bytearray(32)
    i = 6
    for n in range(32):
        key[n] = t[i] ^ 0xA7
        i = (i + 3) % 32
    iv = bytearray(16)
    i = 5
    t2 = t[32:48]
    for n in range(16):
        iv[n] = t2[i] ^ 0x8D
        i = (i + 3) % 16
    return bytes(key), bytes(iv)


KEY, IV = unpack_token(TOKEN)


def decrypt(data):
    p = AES.new(KEY, AES.MODE_CBC, IV).decrypt(data)
    pad = p[-1]
    if not (1 <= pad <= 16 and p[-pad:] == bytes([pad]) * pad):
        raise ValueError("bad padding")
    return p[:-pad]


def encrypt(plain):
    pad = 16 - len(plain) % 16
    return AES.new(KEY, AES.MODE_CBC, IV).encrypt(plain + bytes([pad]) * pad)


def jsonable(o):
    if isinstance(o, bytes):
        return {"$bin": o.hex()}
    if isinstance(o, (list, tuple)):
        return [jsonable(x) for x in o]
    if isinstance(o, dict):
        return {str(jsonable(k)) if not isinstance(k, str) else k: jsonable(v) for k, v in o.items()}
    return o


def parse(plain):
    up = msgpack.Unpacker(raw=False, strict_map_key=False, unicode_errors="surrogateescape")
    up.feed(plain[1:])
    objs = list(up)
    return plain[0], objs


def main():
    src, out = sys.argv[1], sys.argv[2]
    names = {}
    if len(sys.argv) > 3:
        for line in open(sys.argv[3], encoding="utf-8").read().splitlines()[1:]:
            parts = line.split("\t")
            names[f"m!{parts[0]}"] = parts[1]
    os.makedirs(out, exist_ok=True)
    summary = []
    for fn in sorted(os.listdir(src), key=lambda s: (s[0], int(s[2:]) if s[2:].isdigit() else 0)):
        plain = decrypt(open(os.path.join(src, fn), "rb").read())
        fmt, objs = parse(plain)
        name = names.get(fn, fn.replace("!", "_"))
        entry = {"file": fn, "name": name, "format": fmt, "objects": len(objs)}
        doc = {"file": fn, "name": name, "format": fmt}
        if len(objs) == 3 and isinstance(objs[1], list) and objs[1] and isinstance(objs[2], bytes):
            meta, records, checksum = objs
            header, rows = records[0], records[1:]
            body_end = len(plain) - len(msgpack.packb(checksum))
            entry["checksum_ok"] = hashlib.sha256(plain[:body_end]).digest() == checksum or \
                hashlib.sha256(plain[1:body_end]).digest() == checksum
            doc.update(metadata=meta, fields=header,
                       rows=[dict(zip(header, r)) if isinstance(r, list) else r for r in rows])
            entry["rows"] = len(rows)
        else:
            doc["objects"] = objs
        with open(os.path.join(out, f"{name}.json"), "w", encoding="utf-8") as f:
            json.dump(jsonable(doc), f, ensure_ascii=False, indent=1)
        summary.append(entry)
    json.dump(summary, open(os.path.join(out, "_index.json"), "w"), indent=1)
    bad = [s for s in summary if s.get("checksum_ok") is False]
    print(f"{len(summary)} files, {sum(s.get('rows', 0) for s in summary)} rows, checksum mismatches: {len(bad)}")


if __name__ == "__main__":
    main()
