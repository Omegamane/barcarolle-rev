"""Read every cached bundle's AssetBundle object: its m_Dependencies (bundle names) and CAB name.

    PYTHONPATH=.pydeps python3 tools/bundle_deps.py [--jobs 4]

Input : notes/asset_inventory.json + raw/UnityCache/Shared/<name>/<hash128>/__data (+ __info)
Output: notes/bundle_deps.json  {name: {"hash128", "deps": [names], "cab"}}, one entry per bundle name.
        When a name has several cached versions, the one with the newest __info timestamp
        (2nd line, Unix seconds) wins. Resumable: entries already in the output are kept.
"""
import argparse
import json
import os
import sys
from concurrent.futures import ProcessPoolExecutor, as_completed

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
CACHE = os.path.join(REPO, "raw", "UnityCache", "Shared")
OUT = os.path.join(REPO, "notes", "bundle_deps.json")


def info_time(name, h):
    try:
        with open(os.path.join(CACHE, name, h, "__info")) as f:
            return int(f.read().split()[1])
    except Exception:
        return 0


def pick_versions(inventory):
    best = {}
    for it in inventory:
        t = info_time(it["name"], it["hash128"])
        cur = best.get(it["name"])
        if cur is None or t > cur[0]:
            best[it["name"]] = (t, it["hash128"])
    return {n: h for n, (t, h) in best.items()}


def read_one(name, h):
    import UnityPy
    env = UnityPy.load(os.path.join(CACHE, name, h, "__data"))
    for cab, sf in env.file.files.items():
        if not hasattr(sf, "objects"):
            continue
        for o in sf.objects.values():
            if o.class_id == 142:  # AssetBundle
                tt = o.read_typetree()
                return name, {"hash128": h, "deps": list(tt.get("m_Dependencies") or []), "cab": cab,
                              "bundle_name": tt.get("m_AssetBundleName")}
    return name, {"hash128": h, "deps": [], "cab": None, "error": "no AssetBundle object"}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--jobs", type=int, default=4)
    a = ap.parse_args()
    inv = json.load(open(os.path.join(REPO, "notes", "asset_inventory.json")))
    chosen = pick_versions(inv)
    out = json.load(open(OUT)) if os.path.exists(OUT) else {}
    out = {n: v for n, v in out.items() if n in chosen and v.get("hash128") == chosen[n]}
    todo = [(n, h) for n, h in sorted(chosen.items()) if n not in out]
    print(f"{len(chosen)} bundles, {len(out)} done, {len(todo)} to read", flush=True)
    done = 0
    with ProcessPoolExecutor(a.jobs) as ex:
        futs = {ex.submit(read_one, n, h): n for n, h in todo}
        for fu in as_completed(futs):
            n = futs[fu]
            try:
                _, rec = fu.result()
            except Exception as e:
                rec = {"hash128": chosen[n], "deps": [], "cab": None, "error": f"{type(e).__name__}: {e}"}
            out[n] = rec
            done += 1
            if done % 500 == 0:
                json.dump(out, open(OUT + ".tmp", "w"), indent=0, sort_keys=True)
                os.replace(OUT + ".tmp", OUT)
                print(f"  {done}/{len(todo)}", flush=True)
    json.dump(out, open(OUT + ".tmp", "w"), indent=0, sort_keys=True)
    os.replace(OUT + ".tmp", OUT)
    errs = [n for n, v in out.items() if v.get("error")]
    withdeps = sum(1 for v in out.values() if v["deps"])
    print(f"wrote {OUT}: {len(out)} bundles, {withdeps} with dependencies, {len(errs)} errors", flush=True)
    for n in errs[:20]:
        print("  error:", n, out[n]["error"])


if __name__ == "__main__":
    sys.exit(main())
