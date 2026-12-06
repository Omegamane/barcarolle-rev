"""Generate the tables the Go server embeds (internal/gamedata/*.json) from the client dump (re/current -> re/il2cpp-v1.23.0).

    python3 tools/gen_server_tables.py

Outputs:
  master_types.json : {"<id>": "<name>"} of App.MasterDataType in the client (the client can't use other ids)
  userdata.json     : {"<Class>": [[field, kind, csharpType], ...]} for every `: UserDataBase` class,
                      fields in declaration order (= the order of fieldNameArray in the .cctor).
                      kind: int | bool | string | float | double | time | bin | unknown
                      (time = UnixTime, sent as a msgpack float64 of Unix seconds: the client
                      imports it with importRecordValueAtDoubleFromMessagePackMap).
  responses.json    : {"<Endpoint>": {"keys": [...], "outs": [[csharpType, name], ...]}} from
                      notes/api_spec.json extract entries (keys de-duplicated, code order).
  endpoints.json    : {"<Endpoint>": {"auth": bool, "extract": bool}} for every endpoint the client sends
                      (auth = sent with sendApiRequestWithAuthentication, i.e. sealed with the cipherToken).
"""
import json
import os
import re

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DUMP = os.path.join(REPO, "re", "current", "dump.cs")
OUT = os.path.join(REPO, "internal", "gamedata")

INTS = {"int", "uint", "short", "ushort", "byte", "sbyte", "long", "ulong"}


def blocks(lines):
    """Yield (header line, body lines) for every type in dump.cs."""
    i = 0
    while i < len(lines):
        m = re.match(r"^(public|internal|private|protected)[\w ]* (class|struct|enum) (\S+)", lines[i])
        if m:
            j = i + 1
            while j < len(lines) and lines[j] != "}":
                j += 1
            yield m.group(2), m.group(3), lines[i], lines[i + 1:j]
            i = j
        i += 1


def main():
    lines = open(DUMP, encoding="utf-8").read().split("\n")
    enums, structs, userdata = {}, {}, {}
    master_types = {}
    for kind, name, head, body in blocks(lines):
        if kind == "enum":
            m = next((re.search(r"public (\w+) value__", l) for l in body if "value__" in l), None)
            enums[name] = m.group(1) if m else "int"
            if name == "MasterDataType":
                for l in body:
                    c = re.search(r"public const MasterDataType (\w+) = (-?\d+);", l)
                    if c:
                        master_types[int(c.group(2))] = c.group(1)
        elif kind == "struct":
            structs[name] = [re.search(r"public readonly (\S+) (\w+);", l).groups() for l in body
                             if re.search(r"public readonly \S+ \w+;", l) and " static " not in l]
        if kind == "class" and ": UserDataBase " in head:
            userdata[name] = [re.search(r"public readonly (\S+) (\w+);", l).groups() for l in body
                              if re.search(r"^\s+public readonly \S+ \w+;", l)]

    def classify(t):
        if t in INTS:
            return "int"
        if t in ("bool", "string", "float", "double"):
            return t
        if t == "byte[]":
            return "bin"
        if t == "UnixTime":
            return "time"
        if t in enums:
            return "int"
        if t in structs and len(structs[t]) == 1 and structs[t][0][0] in INTS:
            return "int"
        return "unknown"

    os.makedirs(OUT, exist_ok=True)
    json.dump({str(k): v for k, v in sorted(master_types.items())},
              open(os.path.join(OUT, "master_types.json"), "w"), indent=0)
    ud = {c: [[n, classify(t), t] for t, n in fs] for c, fs in sorted(userdata.items())}
    json.dump(ud, open(os.path.join(OUT, "userdata.json"), "w"), indent=0)

    spec = json.load(open(os.path.join(REPO, "notes", "api_spec.json")))["endpoints"]
    resp = {}
    for ep, e in sorted(spec.items()):
        ex = e.get("extract")
        if not ex:
            continue
        outs = re.findall(r"\[Out\] (\S+) (\w+)", ex["signature"])
        resp[ep] = {"keys": list(dict.fromkeys(ex["keys"])), "outs": outs}
    json.dump(resp, open(os.path.join(OUT, "responses.json"), "w"), indent=0)
    eps = {ep: {"auth": any("sendApiRequestWithAuthentication" in c for c in e.get("send", {}).get("calls", [])),
                "extract": "extract" in e}
           for ep, e in sorted(spec.items())}
    json.dump(eps, open(os.path.join(OUT, "endpoints.json"), "w"), indent=0)

    unknown = sorted({(c, f[2]) for c, fs in ud.items() for f in fs if f[1] == "unknown"})
    print(f"{len(master_types)} master types, {len(ud)} user data classes, {len(resp)} extractors, "
          f"{len(eps)} endpoints")
    if unknown:
        print("unclassified field types:", unknown)


if __name__ == "__main__":
    main()
