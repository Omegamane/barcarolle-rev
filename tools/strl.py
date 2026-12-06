"""Decoder for STRL1.00 string tables (`adv_str_NNNNNNN.strd`, episode synopses).

Layout: 'STRL1.00', u32 count, then per entry: u32 id?, u32 charCount?, UTF-8 bytes NUL-terminated.
Only the single-entry form has been seen; parse() is tolerant and falls back to splitting on NUL.
CLI: python3 strl.py <file.strd>
"""
import struct
import sys


def parse(b: bytes):
    if b[:4] != b'STRL':
        raise ValueError('not a STRL file')
    count = struct.unpack_from('<I', b, 8)[0]
    out, p = [], 12
    for _ in range(count):
        if p + 8 > len(b):
            break
        ident, n = struct.unpack_from('<II', b, p)
        p += 8
        e = b.find(b'\0', p)
        e = len(b) if e < 0 else e
        out.append({'id': ident, 'n': n, 'text': b[p:e].decode('utf-8', 'replace')})
        p = e + 1
    return out


if __name__ == '__main__':
    for x in parse(open(sys.argv[1], 'rb').read()):
        print(x['text'])
