"""Generate a first-pass API spec from the Il2CppDumper output.

Usage: python3 gen_api_spec.py <libil2cpp.so> <re/il2cpp-v1.0.5> <out-dir>

For every App.AppApiClient.send<X>ApiRequest / extract<X>ApiResponseContents it
records the C# signature, the string literals (= MessagePack map keys) the
function references in order, and the data types it builds; then it does the
same for each referenced data type's newDataFromMessagePackMap. Keys are listed
in code order, which is close to but not exactly the nesting: always check a
function by hand (tools/dis.sh) before trusting a detail.
"""
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(__file__))
from il2dis import Il2Dis  # noqa: E402

lib, redir, out = sys.argv[1], sys.argv[2], sys.argv[3]
d = Il2Dis(lib, os.path.join(redir, 'script.json'))

# ---- parse dump.cs into classes -------------------------------------------
classes = {}
cur = None
rva = None
cls_re = re.compile(r'^(?:\[.*\] )?(?:public|internal|private|protected)?\s*(?:static |sealed |abstract )*'
                    r'(class|struct|enum) ([^\s:<]+(?:<[^>]*>)?)')
for line in open(os.path.join(redir, 'dump.cs'), encoding='utf-8'):
    if line.startswith('// Namespace:'):
        ns = line.split(':', 1)[1].strip()
        continue
    m = cls_re.match(line)
    if m and not line.startswith('\t'):
        cur = {'kind': m.group(1), 'ns': ns, 'name': m.group(2), 'fields': [], 'methods': []}
        classes.setdefault(m.group(2), cur)
        continue
    if cur is None or not line.startswith('\t'):
        continue
    s = line.strip()
    mm = re.match(r'// RVA: (0x[0-9A-F]+)', s)
    if mm:
        rva = int(mm.group(1), 16)
        continue
    fm = re.match(r'(?:public|private|protected|internal)[\w\s]*? ([\w\.<>\[\], ]+) (\w+); // 0x([0-9A-F]+)$', s)
    if fm and '(' not in s:
        cur['fields'].append({'type': fm.group(1).strip(), 'name': fm.group(2), 'offset': int(fm.group(3), 16)})
        continue
    if '(' in s and s.endswith('{ }'):
        cur['methods'].append({'sig': s[:-3].strip(), 'rva': rva})
        rva = None

api = classes['AppApiClient']


def refs(addr):
    keys, calls = [], []
    for ins, kind, val in d.iter(addr):
        if kind == 'STR':
            keys.append(val)
        elif kind == 'CALL' and not val.startswith('il2cpp::'):
            calls.append(val)
    return keys, calls


SKIP_CALL = re.compile(r'^(System\.|GameFrame\.MessagePack|GameFrame\.SimpleInstance|GameFrame\.StringUtility|'
                       r'App\.AppApiNameExtensions)')


def interesting_calls(calls):
    seen, outl = set(), []
    for c in calls:
        if SKIP_CALL.match(c) or c in seen:
            continue
        seen.add(c)
        outl.append(c)
    return outl


types_needed = set()
endpoints = {}
for m in api['methods']:
    sm = re.search(r' (send|extract)(\w+?)Api(Request|ResponseContents)\((.*)\)$', m['sig'])
    if not sm or m['rva'] is None:
        continue
    which, name = sm.group(1), sm.group(2)
    keys, calls = refs(m['rva'])
    ic = interesting_calls(calls)
    e = endpoints.setdefault(name, {'endpoint': name})
    e[which] = {'signature': m['sig'], 'rva': hex(m['rva']), 'keys': keys, 'calls': ic}
    for c in ic:
        tm = re.match(r'App\.(\w+)\$\$newDataFromMessagePack(Map|Array)', c)
        if tm:
            types_needed.add(tm.group(1))
    for t in re.findall(r'\[Out\] (\w+)(?:\[\])? ', sm.group(4)):
        types_needed.add(t)

# ---- data types -------------------------------------------------------------
types = {}
queue = sorted(types_needed)
while queue:
    t = queue.pop()
    if t in types or t not in classes:
        continue
    c = classes[t]
    info = {'fields': [{'name': f['name'], 'type': f['type']} for f in c['fields']
                       if not f['name'].startswith('<') and f['name'] not in ('emptyInstance',)]}
    for meth in c['methods']:
        if meth['sig'].endswith('.cctor()') and meth['rva']:
            ck, _ = refs(meth['rva'])
            seen = []
            for k in ck:
                if k not in seen:
                    seen.append(k)
            info['field_name_keys'] = seen
    for meth in c['methods']:
        if 'newDataFromMessagePackMap(' in meth['sig'] and meth['rva']:
            keys, calls = refs(meth['rva'])
            info['msgpack_keys'] = keys
            for cc in interesting_calls(calls):
                tm = re.match(r'App\.(\w+)\$\$newDataFromMessagePack(Map|Array)', cc)
                if tm and tm.group(1) != t:
                    queue.append(tm.group(1))
            break
    types[t] = info

os.makedirs(out, exist_ok=True)
json.dump({'endpoints': endpoints, 'types': types}, open(os.path.join(out, 'api_spec.json'), 'w'),
          indent=1, ensure_ascii=False)

# ---- markdown ---------------------------------------------------------------
COMMON_REQ = {'platformType', 'ipAddress', 'loginSessionToken', 'fetchPolicy', 'supportDataFormat'}
with open(os.path.join(out, 'api_spec.md'), 'w', encoding='utf-8') as f:
    f.write('# App API spec (auto-generated, client v1.0.5)\n\n'
            'Generated by `tools/gen_api_spec.py`. Keys are string literals in code order; verify by hand '
            'before relying on nesting. Every request also carries the common fields '
            '(`platformType`, `ipAddress`, `fetchPolicy`, `supportDataFormat`, `loginSessionToken`) added '
            'by `AppApiClient.Connection` - see `protocol.md`.\n\n')
    for name in sorted(endpoints):
        e = endpoints[name]
        f.write(f'## {name}\n\n')
        for which in ('send', 'extract'):
            if which not in e:
                continue
            x = e[which]
            f.write(f'**{which}** `{x["rva"]}`  \n`{x["signature"]}`\n\n')
            if x['keys']:
                f.write('- keys: ' + ', '.join(f'`{k}`' for k in x['keys']) + '\n')
            if x['calls']:
                f.write('- calls: ' + ', '.join(f'`{c}`' for c in x['calls'][:25]) + '\n')
            f.write('\n')
    f.write('# Data types\n\n')
    for t in sorted(types):
        info = types[t]
        f.write(f'## {t}\n\n')
        if info.get('field_name_keys'):
            f.write('- wire keys (fieldNameArray): ' + ', '.join(f'`{k}`' for k in info['field_name_keys']) + '\n')
        if info.get('msgpack_keys'):
            f.write('- msgpack keys: ' + ', '.join(f'`{k}`' for k in info['msgpack_keys']) + '\n')
        if info['fields']:
            f.write('- fields: ' + ', '.join(f'`{x["name"]}: {x["type"]}`' for x in info['fields']) + '\n')
        f.write('\n')
print(f'{len(endpoints)} endpoints, {len(types)} data types')
