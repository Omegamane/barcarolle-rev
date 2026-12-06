#!/bin/sh
P=$(cd "$(dirname "$0")/.." && pwd)
exec env PYTHONPATH=${PYLIB:-$P/.pydeps} python3 "$P/tools/xref.py" "${LIB:-$P/re/current/libil2cpp.so}" "$P/re/current/script.json" "$@"
