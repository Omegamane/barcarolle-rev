"""Decoder for the game's compiled adventure scripts (EVSC4.00, `eventdataNNNNNNN.evsc`).

Format (GameFrame.EVSCHeader / EVSCCommand in dump.cs):
  0x00  char[8]  'EVSC4.00'
  0x08  u32 commandOffset, commandCount, stringOffset, stringSize,
            debugInfoOffset, debugInfoCount, debugStringOffset, debugStringSize, requestStackSize
  commands: commandCount x 8 bytes  { u8 type; u8 pad[3] (0xFF); u32 value }
     type 0 INSTRUCTION  value = instructionNo | argCount << 16; the next argCount commands are its args
     type 1 INTEGER, 2 FLOAT, 3 STRING (byte offset into the string table), 4 STACK_VARIABLE
  strings: NUL-terminated UTF-8; `$n` inside message text is a line break.
Instruction numbers < 30 are EVSCSystemInstructionNo; >= 30 are AdvUserInstructionNo + 30.

CLI: python3 evsc.py <file.evsc>         -> readable listing
     python3 evsc.py --json <file.evsc>  -> decoded commands as JSON

encode() writes the format back (internal/prepare/guides.go is the Go version, for the stand-in tutorial guides);
encode(parse(b)) == b for the cached prologue scripts 91-94.
"""
import json
import struct
import sys

SYSTEM = ['ADD', 'SUB', 'MUL', 'DIV', 'REM', 'PLUS', 'MINUS', 'LESS', 'LEQUAL', 'GREATER', 'GEQUAL',
          'EQUAL', 'NOTEQUAL', 'MOV', 'ADDMOV', 'SUBMOV', 'MULMOV', 'DIVMOV', 'REMMOV', 'NONE_19', 'GOTO',
          'END', 'IF', 'PUSHSTACK', 'POPSTACK', 'AND', 'OR', 'NOT', 'NONE_28', 'NOP']
USER = ['NOP', 'READ_MESSAGE', 'WAIT_WORK', 'OPEN_EPISODE', 'CLOSE_EPISODE', 'CHARA_DELETE',
        'CHARA_DISP_REGISTRATION', 'CHARA_ACTION_JUMP', 'FILE_PRELOAD', 'CHARA_MOVE', 'DISP_EXECUTION',
        'CHARA_OUT', 'CHARA_SLIDE', 'WHITE_IN', 'WHITE_OUT', 'BLACK_IN', 'BLACK_OUT', 'SHAKE',
        'CAMERA_ZOOM_RESET', 'CAMERA_ZOOM', 'SE_STOP', 'SE_START', 'BGM_STOP', 'BGM_START', 'BG_DISP',
        'BRANCH_DISP', 'BRANCH_RESULT', 'MESSAGE_WINDOW_DISP_SWITCH', 'EMOTION_SWITCH', 'MOVIE_PLAY',
        'TALK_BRIGHTNESS', 'COLOR_IN_H', 'COLOR_OUT_H', 'FILE_LOAD', 'CHARA_EFFECT_ANIMATION', 'STOP_MOVIE',
        'CHARA_MASK', 'BLACK_FRAME_ON', 'BLACK_FRAME_OFF', 'DARK_EFFECT_ON', 'DARK_EFFECT_OFF',
        'STILL_DELETE', 'STILL_DISP_REGISTRATION', 'STILL_OUT', 'BG_DISP_FILTER']
USER_BASE = 30


def op_name(no):
    if no < USER_BASE:
        return SYSTEM[no] if no < len(SYSTEM) else f'SYS_{no}'
    u = no - USER_BASE
    return USER[u] if u < len(USER) else f'USER_{u}'


class Var:
    """A STACK_VARIABLE argument."""
    def __init__(self, n):
        self.n = n

    def __repr__(self):
        return f'var{self.n}'


class Expr:
    """An INSTRUCTION used as an operand, e.g. IF(NOTEQUAL(var, 0), target)."""
    def __init__(self, op, args):
        self.op, self.args = op, args

    def __repr__(self):
        return f'{self.op}(' + ', '.join(repr(a) for a in self.args) + ')'


def parse(b: bytes):
    """-> dict(header=..., commands=[{'index', 'op', 'no', 'args'}])"""
    if b[:4] != b'EVSC':
        raise ValueError('not an EVSC file')
    names = ('commandOffset', 'commandCount', 'stringOffset', 'stringSize', 'debugInfoOffset',
             'debugInfoCount', 'debugStringOffset', 'debugStringSize', 'requestStackSize')
    h = dict(zip(names, struct.unpack_from('<9I', b, 8)))
    h['version'] = b[4:8].decode('ascii')
    strtab = b[h['stringOffset']:h['stringOffset'] + h['stringSize']]

    def s_at(o):
        e = strtab.find(b'\0', o)
        return strtab[o:e if e >= 0 else len(strtab)].decode('utf-8', 'replace')

    raw = [struct.unpack_from('<B3xI', b, h['commandOffset'] + 8 * i) for i in range(h['commandCount'])]
    i32 = lambda v: struct.unpack('<i', struct.pack('<I', v))[0]  # noqa: E731

    def operand(i):
        """Operands are prefix expressions: an INSTRUCTION operand takes its own args."""
        ty, v = raw[i]
        if ty == 0:
            no, argc = v & 0xFFFF, v >> 16
            args, j = [], i + 1
            for _ in range(argc):
                if j >= len(raw):
                    break
                a, j = operand(j)
                args.append(a)
            return Expr(op_name(no), args), j
        if ty == 1:
            return i32(v), i + 1
        if ty == 2:
            return struct.unpack('<f', struct.pack('<I', v))[0], i + 1
        if ty == 3:
            return s_at(v), i + 1
        if ty == 4:
            return Var(i32(v)), i + 1
        return f'?{ty}:{v}', i + 1

    cmds, i = [], 0
    while i < len(raw):
        x, j = operand(i)
        if isinstance(x, Expr):
            cmds.append({'index': i, 'op': x.op, 'no': raw[i][1] & 0xFFFF, 'args': x.args})
        else:  # a bare operand at statement level: keep it visible
            cmds.append({'index': i, 'op': 'OPERAND', 'no': -1, 'args': [x]})
        i = j
    return {'header': h, 'commands': cmds}


def op_no(name):
    if name in SYSTEM:
        return SYSTEM.index(name)
    return USER_BASE + USER.index(name)


def encode(commands, request_stack_size=2048):
    """commands: [(op name, [args])] or parse()'s command dicts. Args: int, float, str, Var, Expr
    (prefix expressions, as parse() returns them). Like the game's compiler, every string operand
    gets its own copy in the table (no sharing), NUL-terminated and zero-padded to 4 bytes."""
    words, strtab = [], bytearray()

    def put(x):
        if isinstance(x, Expr):
            words.append((0, op_no(x.op) | len(x.args) << 16))
            for a in x.args:
                put(a)
        elif isinstance(x, Var):
            words.append((4, x.n & 0xFFFFFFFF))
        elif isinstance(x, bool) or not isinstance(x, (int, float, str)):
            raise TypeError(f'EVSC operand {x!r}')
        elif isinstance(x, int):
            words.append((1, x & 0xFFFFFFFF))
        elif isinstance(x, float):
            words.append((2, struct.unpack('<I', struct.pack('<f', x))[0]))
        else:
            words.append((3, len(strtab)))
            b = x.encode('utf-8') + b'\0'
            strtab.extend(b + bytes(-len(b) % 4))

    for c in commands:
        op, args = (c['op'], c['args']) if isinstance(c, dict) else c
        if op == 'OPERAND':
            put(args[0])
        else:
            put(Expr(op, list(args)))
    cmd_off = 0x2C
    str_off = cmd_off + 8 * len(words)
    end = str_off + len(strtab)
    head = b'EVSC4.00' + struct.pack('<9I', cmd_off, len(words), str_off, len(strtab), end, 0, end, 0,
                                     request_stack_size)
    return head + b''.join(struct.pack('<B3sI', t, b'\xff\xff\xff', v) for t, v in words) + bytes(strtab)


def message_text(s):
    return s.replace('$n', '\n')


def render(script, voice_name=None, title=None):
    """Readable listing: dialogue as `Speaker「text」`, stage directions in [brackets].
    voice_name(id) -> clip name or None."""
    out = []
    if title:
        out += [f'# {title}', '']
    for c in script['commands']:
        op, a = c['op'], c['args']
        if op == 'READ_MESSAGE' and len(a) >= 2:
            name, text = a[0], message_text(a[1])
            voice = a[4] if len(a) > 4 and isinstance(a[4], int) and a[4] else None
            v = ''
            if voice:
                vn = voice_name(voice) if voice_name else None
                v = f'    ; voice {voice}' + (f' {vn}' if vn else '')
            if name:
                out.append(f'{name}「' + text.replace('\n', '\n　') + '」' + v)
            else:
                out.append(text + v)
            out.append('')
        elif op == 'BRANCH_DISP':
            out.append('[CHOICE] ' + ' / '.join(str(x) for x in a))
        elif op in ('FILE_LOAD', 'FILE_PRELOAD', 'WAIT_WORK', 'DISP_EXECUTION', 'TALK_BRIGHTNESS',
                    'MESSAGE_WINDOW_DISP_SWITCH', 'NOP', 'PUSHSTACK', 'POPSTACK'):
            continue  # engine plumbing
        else:
            out.append(f'[{op} ' + ', '.join(repr(x) if isinstance(x, str) else str(x) for x in a) + ']')
    return '\n'.join(out).rstrip() + '\n'


def to_json(script):
    def conv(x):
        if isinstance(x, Var):
            return {'var': x.n}
        if isinstance(x, Expr):
            return {'op': x.op, 'args': [conv(a) for a in x.args]}
        return x
    return {'header': script['header'],
            'commands': [{**c, 'args': [conv(x) for x in c['args']]} for c in script['commands']]}


if __name__ == '__main__':
    as_json = sys.argv[1] == '--json'
    path = sys.argv[2] if as_json else sys.argv[1]
    sc = parse(open(path, 'rb').read())
    if as_json:
        json.dump(to_json(sc), sys.stdout, ensure_ascii=False, indent=1)
    else:
        sys.stdout.write(render(sc))
