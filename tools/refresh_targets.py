"""List the UserInfoRefreshTargets a method ORs together (static field loads after the TypeInfo).

usage: PYTHONPATH=.pydeps python3 tools/refresh_targets.py <Class$$method | addr> ...
Heuristic: an `ldp xA, xB, [xR, #off]` followed within 6 instructions by a call to
UserInfoRefreshTargets$$op_* or a refresh task's createTask; off names the static field.
"""
import re, subprocess, sys, os

P = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DUMP = os.path.join(P, 're/current/dump.cs')

def target_names():
    names, on = {}, False
    for line in open(DUMP, encoding='utf-8'):
        if 'public struct UserInfoRefreshTargets' in line:
            on = True
        elif on:
            m = re.search(r'static readonly UserInfoRefreshTargets (\w+); // 0x([0-9A-F]+)', line)
            if m:
                names[int(m.group(2), 16)] = m.group(1)
            elif 'public int value0' in line:
                break
    return names

def main():
    names = target_names()
    for arg in sys.argv[1:]:
        out = subprocess.run([os.path.join(P, 'tools/dis.sh'), arg], capture_output=True, text=True).stdout
        found = []
        lines = out.splitlines()
        for i, line in enumerate(lines):
            mm = re.search(r'ldp\s+x\d+, x\d+, \[x\d+, #0x([0-9a-f]+)\]', line)
            if not mm:
                # also `ldr xA, [xR, #off]` + `ldr xB, [xR, #off+8]` (the 16-byte struct loaded in two halves)
                mm = re.search(r'ldr\s+x\d+, \[(x\d+), #0x([0-9a-f]+)\]', line)
                if not mm or i + 1 >= len(lines):
                    continue
                m2 = re.search(r'ldr\s+x\d+, \[(x\d+), #0x([0-9a-f]+)\]', lines[i + 1])
                if not m2 or m2.group(1) != mm.group(1) or int(m2.group(2), 16) != int(mm.group(2), 16) + 8:
                    continue
                mm = re.match(r'(.*)', mm.group(2))
            nxt = ' '.join(lines[i + 1:i + 9])
            if re.search(r'UserInfoRefreshTargets\$\$|UserInfoRefreshTask\$\$create|RewardObtainingRefreshTask\$\$create', nxt):
                off = int(mm.group(1), 16)
                if off in names:
                    found.append(names[off])
        hdr = out.splitlines()[0] if out else arg
        print(hdr.replace('----', '').strip(), '->', ', '.join(found) or '(none)')

main()
