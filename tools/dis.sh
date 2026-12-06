#!/bin/sh
# usage: tools/dis.sh <addr|MethodName> ...   (needs capstone+pyelftools on PYTHONPATH)
P=$(cd "$(dirname "$0")/.." && pwd)
LIB=${LIB:-$P/re/current/libil2cpp.so}
exec env PYTHONPATH=${PYLIB:-$P/.pydeps} python3 "$P/tools/il2dis.py" "$LIB" "$P/re/current/script.json" "$@"
