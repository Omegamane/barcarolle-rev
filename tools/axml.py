"""Minimal Android binary XML (AXML) dumper. Usage: python3 axml.py file.xml"""
import struct, sys

def strings(d, off):
    _, hsz, csz, n, _, flags, so, _ = struct.unpack_from('<HHIIIIII', d, off)
    utf8 = flags & 0x100
    offs = struct.unpack_from('<%dI' % n, d, off + hsz)
    out = []
    for o in offs:
        p = off + so + o
        if utf8:
            l = d[p]; p += 2 if l & 0x80 else 1
            l = d[p]; 
            if l & 0x80: l = ((l & 0x7f) << 8) | d[p + 1]; p += 2
            else: p += 1
            out.append(d[p:p + l].decode('utf-8', 'replace'))
        else:
            l = struct.unpack_from('<H', d, p)[0]; p += 2
            if l & 0x8000: l = ((l & 0x7fff) << 16) | struct.unpack_from('<H', d, p)[0]; p += 2
            out.append(d[p:p + l * 2].decode('utf-16-le', 'replace'))
    return out

def dump(path):
    d = open(path, 'rb').read()
    off = 8; S = []; depth = 0
    while off < len(d):
        t, hsz, csz = struct.unpack_from('<HHI', d, off)
        if t == 0x0001: S = strings(d, off)
        elif t == 0x0102:
            ns, name, aoff, asz, acnt = struct.unpack_from('<iiHHH', d, off + 16)
            attrs = []
            for i in range(acnt):
                a = off + 16 + aoff + i * asz
                ans, an, araw, _, _, dt, dv = struct.unpack_from('<iiiHBBI', d, a)
                if araw >= 0: v = S[araw]
                elif dt == 0x12: v = 'true' if dv else 'false'
                elif dt == 0x01: v = '@0x%08x' % dv
                elif dt in (0x10, 0x11): v = str(dv)
                else: v = '(type %#x) %#x' % (dt, dv)
                attrs.append(f'{S[an]}="{v}"')
            print('  ' * depth + f'<{S[name]} ' + ' '.join(attrs) + '>'); depth += 1
        elif t == 0x0103: depth -= 1
        elif t == 0x0104:
            idx = struct.unpack_from('<i', d, off + 16)[0]
            if idx >= 0: print('  ' * depth + repr(S[idx].strip()))
        off += csz

if __name__ == '__main__':
    for p in sys.argv[1:]:
        print('==', p); dump(p)
