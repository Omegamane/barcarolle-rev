"""Annotated ARM64 disassembler for libil2cpp.so using Il2CppDumper's script.json.

CLI:    python3 il2dis.py <libil2cpp.so> <script.json> <addr|MethodName> ...
Module: d = Il2Dis(lib, script); for ins, note in d.iter(addr): ...
Needs capstone + pyelftools.
"""
import bisect
import json
import os
import pickle
import sys

from capstone import CS_ARCH_ARM64, CS_MODE_ARM, Cs
from capstone.arm64 import ARM64_OP_IMM, ARM64_OP_MEM, ARM64_OP_REG
from elftools.elf.elffile import ELFFile

HELPERS = {0x7ef81c: 'il2cpp::InitRuntimeMetadata', 0x7ef7c0: 'il2cpp::WriteBarrier',
           0x7ef830: 'il2cpp::NewArray', 0x7ef8cc: 'il2cpp::RunClassCtor', 0x7ef8f8: 'il2cpp::NewObject'}
NO_DEST = ('st', 'cmp', 'cmn', 'tst', 'b', 'cb', 'tb', 'ret', 'fcmp')


class Il2Dis:
    def __init__(self, lib, script):
        cache = script + '.pkl'
        if os.path.exists(cache) and os.path.getmtime(cache) >= os.path.getmtime(script):
            self.meth, self.data = pickle.load(open(cache, 'rb'))
        else:
            j = json.load(open(script, encoding='utf-8'))
            self.meth = {m['Address']: m['Name'] for m in j['ScriptMethod']}
            self.data = {}
            for m in j.get('ScriptString', []):
                self.data[m['Address']] = ('STR', m['Value'])
            for m in j.get('ScriptMetadata', []):
                self.data[m['Address']] = ('META', m['Name'])
            for m in j.get('ScriptMetadataMethod', []):
                self.data[m['Address']] = ('MMETH', m['Name'])
            pickle.dump((self.meth, self.data), open(cache, 'wb'))
        self.by_name = {}
        for a, n in self.meth.items():
            self.by_name.setdefault(n, a)
        self.starts = sorted(self.meth)
        f = open(lib, 'rb')
        elf = ELFFile(f)
        self.segs = [(s['p_vaddr'], s['p_offset'], s['p_filesz'])
                     for s in elf.iter_segments() if s['p_type'] == 'PT_LOAD']
        self.relocs = {}
        for sec in elf.iter_sections():
            if sec.header['sh_type'] == 'SHT_RELA':
                for r in sec.iter_relocations():
                    if r['r_info_type'] == 1027:  # R_AARCH64_RELATIVE
                        self.relocs[r['r_offset']] = r['r_addend']
        self.raw = open(lib, 'rb').read()
        self.md = Cs(CS_ARCH_ARM64, CS_MODE_ARM)
        self.md.detail = True

    def read(self, va, n):
        for v, o, fs in self.segs:
            if v <= va < v + fs:
                return self.raw[o + va - v:o + va - v + n]
        return b''

    def label(self, a):
        """('STR'|'META'|'MMETH', value) for a metadata slot or pointer to one."""
        if a in self.data:
            return self.data[a]
        t = self.relocs.get(a)
        if t is not None and t in self.data:
            return self.data[t]
        return None

    def resolve(self, x):
        if isinstance(x, int):
            return x
        if x.startswith('0x'):
            return int(x, 16)
        return self.by_name[x]

    def func_end(self, addr):
        i = bisect.bisect_right(self.starts, addr)
        return self.starts[i] if i < len(self.starts) else addr + 4000

    def iter(self, addr):
        """Yield (ins, kind, value) where kind in STR/META/MMETH/CALL/None."""
        addr = self.resolve(addr)
        code = self.read(addr, self.func_end(addr) - addr)
        regs = {}
        for ins in self.md.disasm(code, addr):
            kind = val = None
            m = ins.mnemonic
            ops = ins.operands
            if m == 'adrp':
                regs[ops[0].reg] = ops[1].imm
            elif m in ('add', 'ldr', 'ldrb', 'ldrsw', 'str') and len(ops) >= 2:
                a = None
                if m == 'add' and len(ops) == 3 and ops[1].type == ARM64_OP_REG and ops[1].reg in regs \
                        and ops[2].type == ARM64_OP_IMM:
                    a = regs[ops[1].reg] + ops[2].imm
                elif ops[1].type == ARM64_OP_MEM and ops[1].mem.base in regs:
                    a = regs[ops[1].mem.base] + ops[1].mem.disp
                if a is not None:
                    lab = self.label(a)
                    if lab:
                        kind, val = lab
            if m in ('bl', 'b') and ops and ops[0].type == ARM64_OP_IMM:
                t = ops[0].imm
                n = self.meth.get(t) or HELPERS.get(t)
                if n:
                    kind, val = 'CALL', n
            if m != 'adrp' and ops and ops[0].type == ARM64_OP_REG and not m.startswith(NO_DEST):
                regs.pop(ops[0].reg, None)
            if m == 'ldp':
                for o in ops[:2]:
                    if o.type == ARM64_OP_REG:
                        regs.pop(o.reg, None)
            if m.startswith('bl'):
                regs.clear()
            yield ins, kind, val

    def dump(self, addr, out=sys.stdout):
        addr = self.resolve(addr)
        print(f'---- {self.meth.get(addr, hex(addr))} @ {addr:#x}', file=out)
        for ins, kind, val in self.iter(addr):
            note = '' if kind is None else (val if kind == 'CALL' else f'*{kind} {val!r}' if kind == 'STR' else f'*{kind} {val}')
            print(f'{ins.address:#x}: {ins.mnemonic:6} {ins.op_str:40} {note}', file=out)


if __name__ == '__main__':
    d = Il2Dis(sys.argv[1], sys.argv[2])
    for a in sys.argv[3:]:
        d.dump(a)
