import struct, sys, json
p = sys.argv[1]; out = sys.argv[2]
d = open(p,'rb').read()
h = struct.unpack_from('<64i', d, 0)
assert h[0] == -89017937 or (h[0] & 0xffffffff) == 0xFAB11BAF, hex(h[0])
ver = h[1]
slOff, slSize, sldOff, sldSize, sOff, sSize = h[2:8]
lits = []
for i in range(slSize // 8):
    ln, di = struct.unpack_from('<Ii', d, slOff + i*8)
    b = d[sldOff+di: sldOff+di+ln]
    lits.append(b.decode('utf-8','replace'))
json.dump(lits, open(out,'w',encoding='utf-8'), ensure_ascii=False, indent=0)
print('version', ver, 'literals', len(lits))
