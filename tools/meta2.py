import struct, sys, json
p, out = sys.argv[1], sys.argv[2]
d = open(p,'rb').read()
h = struct.unpack_from('<70i', d, 0)
def cstr(i):
    o = h[6] + i; e = d.index(b'\0', o); return d[o:e].decode('utf-8','replace')
TD=88
assert h[41] % TD == 0, h[41] % TD
types=[]
for i in range(h[41]//TD):
    f = struct.unpack_from('<16i8H2I', d, h[40]+i*TD)
    types.append(dict(name=cstr(f[0]), ns=cstr(f[1]), declaring=f[3], parent=f[4], fieldStart=f[8], methodStart=f[9], nfield=f[18], nmethod=f[16], nested=f[12], nnested=f[20]))
fields=[struct.unpack_from('<3i', d, h[24]+i*12) for i in range(h[25]//12)]
methods=[struct.unpack_from('<6i4H', d, h[12]+i*32) for i in range(h[13]//32)]
params=[struct.unpack_from('<3i', d, h[22]+i*12) for i in range(h[23]//12)]
fdv=[struct.unpack_from('<3i', d, h[16]+i*12) for i in range(h[17]//12)]
field_owner={}
for ti,t in enumerate(types):
    for k in range(t['nfield']): field_owner[t['fieldStart']+k]=ti
def full(ti):
    t=types[ti]; n=t['name']
    if t['declaring']>=0:
        pass
    return (t['ns']+'.' if t['ns'] else '')+n
# dump schema: types with fields and methods
dump=[]
for ti,t in enumerate(types):
    fl=[cstr(fields[t['fieldStart']+k][0]) for k in range(t['nfield'])]
    ml=[]
    for k in range(t['nmethod']):
        m=methods[t['methodStart']+k]
        pn=[cstr(params[m[3]+j][0]) for j in range(m[9])]
        ml.append(cstr(m[0])+'('+','.join(pn)+')')
    dump.append(dict(i=ti,ns=t['ns'],name=t['name'],decl=t['declaring'],parent=t['parent'],fields=fl,methods=ml))
json.dump(dump, open(out+'/types.json','w'), ensure_ascii=False)
# default value blobs
base=h[18]; ends=sorted(set(x[2] for x in fdv))+[h[19]]
blobs=[]
for fi,tyi,di in fdv:
    nxt=next(e for e in ends if e>di)
    ti=field_owner.get(fi,-1)
    blobs.append(dict(owner=full(ti) if ti>=0 else '?', field=cstr(fields[fi][0]), maxlen=nxt-di, hex=d[base+di:base+nxt].hex()))
json.dump(blobs, open(out+'/defaults.json','w'))
print('types',len(types),'fields',len(fields),'methods',len(methods),'defaults',len(blobs))
