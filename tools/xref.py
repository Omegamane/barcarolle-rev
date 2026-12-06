"""Find BL/B call sites of a function in libil2cpp.so.
Usage: python3 xref.py <libil2cpp.so> <script.json> <addr|MethodName> ...
"""
import bisect, os, struct, sys
sys.path.insert(0, os.path.dirname(__file__))
from il2dis import Il2Dis
d = Il2Dis(sys.argv[1], sys.argv[2])
v, o, fs = d.segs[0]
code = d.raw[o:o + fs]
words = struct.unpack_from('<%dI' % (len(code) // 4), code)
targets = {d.resolve(a): a for a in sys.argv[3:]}
hits = {t: [] for t in targets}
for i, w in enumerate(words):
    if (w & 0x7C000000) == 0x14000000:  # B / BL
        imm = w & 0x03FFFFFF
        if imm & 0x02000000: imm -= 0x04000000
        t = v + i * 4 + imm * 4
        if t in hits: hits[t].append(v + i * 4)
for t, sites in hits.items():
    print(f'== {d.meth.get(t, hex(t))} ({len(sites)} callers)')
    for s in sites:
        j = bisect.bisect_right(d.starts, s) - 1
        f = d.starts[j]
        print(f'  {s:#x}  in {d.meth[f]} (+{s - f:#x})')
